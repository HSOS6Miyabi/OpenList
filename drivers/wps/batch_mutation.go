package wps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const batchAttempts = 3

// Only the documented pending-task rejection allows another POST. A
// transport error or an item failure may mean the mutation already ran.
func (d *Wps) batchMutation(ctx context.Context, groupID int64, action string, body map[string]interface{}) error {
	url := d.driveURL(fmt.Sprintf("/api/v3/groups/%d/files/batch/%s", groupID, action))
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		resp, err := d.jsonRequest(ctx).SetBody(body).Post(url)
		if err != nil {
			return err
		}
		var result apiResult
		if err := json.Unmarshal(resp.Body(), &result); err != nil {
			return fmt.Errorf("wps batch %s response: %w", action, err)
		}
		if resp.StatusCode() == http.StatusForbidden && result.Result == "fileTaskDuplicated" && attempt < batchAttempts {
			timer := time.NewTimer(500 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
				continue
			}
		}
		if err := checkAPI(resp, result); err != nil {
			return err
		}
		if !resp.IsSuccess() || result.Result != "ok" {
			return fmt.Errorf("wps batch %s missing success acknowledgement (HTTP %d)", action, resp.StatusCode())
		}
		return validateBatchItems(action, resp.Body())
	}
}

// WPS may acknowledge the request while rejecting an individual file.
func validateBatchItems(action string, data []byte) error {
	var ack map[string]json.RawMessage
	if err := json.Unmarshal(data, &ack); err != nil {
		return err
	}
	for _, key := range []string{"failed", "failures", "failed_files", "failed_list"} {
		if raw, ok := ack[key]; ok {
			var failures []json.RawMessage
			if json.Unmarshal(raw, &failures) != nil || len(failures) > 0 {
				return fmt.Errorf("wps batch %s: %s indicates failure or invalid list", action, key)
			}
		}
	}
	if raw, ok := ack["failed_count"]; ok && !batchZero(raw) {
		return fmt.Errorf("wps batch %s: invalid or nonzero failed_count", action)
	}
	raw := ack["fileinfo"]
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '{' {
		return validateBatchItem(action, raw)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("wps batch %s fileinfo: %w", action, err)
	}
	for _, item := range items {
		if err := validateBatchItem(action, item); err != nil {
			return err
		}
	}
	return nil
}

func batchZero(raw json.RawMessage) bool {
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return false
	}
	v, err := strconv.ParseInt(n.String(), 10, 64)
	return err == nil && v == 0
}

func validateBatchItem(action string, raw json.RawMessage) error {
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil || item == nil {
		return fmt.Errorf("wps batch %s: invalid item", action)
	}
	if value, ok := item["success"]; ok && string(value) != "true" {
		return fmt.Errorf("wps batch %s: item unsuccessful", action)
	}
	if code, ok := item["code"]; ok && !batchZero(code) {
		return fmt.Errorf("wps batch %s: invalid or nonzero item code", action)
	}
	for _, key := range []string{"result", "status", "state"} {
		var status string
		if value := item[key]; len(value) == 0 || value[0] != '"' {
			continue
		} else if err := json.Unmarshal(value, &status); err != nil {
			return err
		}
		switch strings.ToLower(status) {
		case "ok", "success", "succeed", "succeeded":
			continue
		case "moved":
			if action == "move" {
				continue
			}
		case "copied":
			if action == "copy" {
				continue
			}
		case "deleted":
			if action == "delete" {
				continue
			}
		}
		return fmt.Errorf("wps batch %s: item %s indicates failure", action, key)
	}
	return nil
}
