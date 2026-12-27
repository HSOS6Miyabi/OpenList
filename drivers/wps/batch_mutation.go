package wps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-resty/resty/v2"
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
		// Resty v2 defaults to replaying transport errors when there are no
		// conditions. Override that default on this request only. The client's
		// explicit session renewal condition still runs after this one.
		resp, err := d.jsonRequest(ctx).SetBody(body).
			AddRetryCondition(func(*resty.Response, error) bool { return false }).
			Post(url)
		if err != nil {
			return err
		}
		fields, err := batchObject(resp.Body())
		if err != nil {
			return fmt.Errorf("wps batch %s response: %w", action, err)
		}
		var result apiResult
		if err := json.Unmarshal(resp.Body(), &result); err != nil {
			return fmt.Errorf("wps batch %s response: %w", action, err)
		}
		if resp.StatusCode() == http.StatusForbidden && result.Result == "fileTaskDuplicated" && onlyBatchRejection(fields) && attempt < batchAttempts {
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
		return validateBatchFields(action, fields)
	}
}

// Unlike struct or map unmarshalling, this never allows a later result
// to replace an earlier one, including escaped and case-variant keys.
func batchObject(data []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, fmt.Errorf("invalid batch object")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("invalid batch key")
		}
		key = strings.ToLower(key)
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate batch field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, fmt.Errorf("invalid batch object ending")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing batch response data")
	}
	return fields, nil
}

// Additional fields could describe items already processed. Only replay
// the documented pending error envelope, optionally carrying a message.
func onlyBatchRejection(fields map[string]json.RawMessage) bool {
	for key, raw := range fields {
		switch key {
		case "result":
		case "msg":
			if len(raw) == 0 || raw[0] != '"' {
				return false
			}
		default:
			return false
		}
	}
	return fields["result"] != nil
}

// WPS may acknowledge the request while rejecting an individual file.
func validateBatchFields(action string, ack map[string]json.RawMessage) error {
	if err := validateBatchStatus(action, ack, true); err != nil {
		return err
	}
	for _, key := range []string{"failed", "failures", "failed_files", "failed_list"} {
		if raw, ok := ack[key]; ok {
			if string(raw) == "null" {
				continue
			}
			var failures []json.RawMessage
			if len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &failures) != nil || len(failures) > 0 {
				return fmt.Errorf("wps batch %s: %s indicates failure or invalid list", action, key)
			}
		}
	}
	if raw, ok := ack["failed_count"]; ok && string(raw) != "null" && !batchZero(raw) {
		return fmt.Errorf("wps batch %s: invalid or nonzero failed_count", action)
	}
	raw := ack["fileinfo"]
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '{' {
		return validateBatchItem(action, raw)
	}
	if raw[0] != '[' {
		return fmt.Errorf("wps batch %s: malformed fileinfo", action)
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
	item, err := batchObject(raw)
	if err != nil {
		return fmt.Errorf("wps batch %s: invalid item: %w", action, err)
	}
	return validateBatchStatus(action, item, false)
}

func validateBatchStatus(action string, item map[string]json.RawMessage, topLevel bool) error {
	if value, ok := item["success"]; ok && string(value) != "null" && string(value) != "true" {
		return fmt.Errorf("wps batch %s: item unsuccessful", action)
	}
	if code, ok := item["code"]; ok && string(code) != "null" && !batchZero(code) {
		return fmt.Errorf("wps batch %s: invalid or nonzero item code", action)
	}
	for _, key := range []string{"result", "status", "state"} {
		value := item[key]
		if len(value) == 0 || (!topLevel && string(value) == "null") {
			continue
		}
		var status string
		if value[0] != '"' || json.Unmarshal(value, &status) != nil {
			return fmt.Errorf("wps batch %s: malformed %s", action, key)
		}
		if !topLevel && status == "" {
			continue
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
		case "recovered", "restored":
			if action == "recover" {
				continue
			}
		}
		return fmt.Errorf("wps batch %s: item %s indicates failure", action, key)
	}
	return nil
}
