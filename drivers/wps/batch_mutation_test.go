package wps

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestBatchItemAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		action, body string
		ok           bool
	}{
		{"delete", `{"result":"ok"}`, true},
		{"delete", `{"fileinfo":{"state":"DELETED","status":"success","code":"0"}}`, true},
		{"move", `{"failed_count":0,"failed":[],"fileinfo":[{"status":"moved","success":true}]}`, true},
		{"copy", `{"fileinfo":{"status":"copied","result":"ok","state":"succeeded"}}`, true},
		{"copy", `{"fileinfo":{"result":"ok","status":"moved"}}`, false},
		{"move", `{"fileinfo":[{"result":"ok"},{"state":"failed"}]}`, false},
		{"delete", `{"fileinfo":{"success":false}}`, false},
		{"move", `{"fileinfo":{"code":"1"}}`, false},
		{"move", `{"fileinfo":{"code":-2}}`, false},
		{"move", `{"failed_count":"1"}`, false},
		{"delete", `{"failed_files":[4]}`, false},
		{"copy", `{"failed_list":[{}]}`, false},
		{"copy", `{"failures":["error"]}`, false},
		{"copy", `{"failed":[1]}`, false},
		{"copy", `{"fileinfo":[null]}`, false},
	} {
		if err := validateBatchItems(tc.action, []byte(tc.body)); (err == nil) != tc.ok {
			t.Errorf("%s %s: %v", tc.action, tc.body, err)
		}
	}
}

func TestBatchMutationRetryPolicy(t *testing.T) {
	const pending = `{"result":"fileTaskDuplicated"}`
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		calls   int
		wantErr string
	}{
		{"accepted after pending", 403, pending, 2, ""},
		{"pending exhausted", 403, pending, 3, "fileTaskDuplicated"},
		{"wrong status", 400, pending, 1, "fileTaskDuplicated"},
		{"other rejection", 403, `{"result":"permissionDenied"}`, 1, "permissionDenied"},
		{"item rejection", 200, `{"result":"ok","fileinfo":{"result":"ok","state":"deleted"}}`, 1, "state"},
		{"empty acknowledgement", 200, `{}`, 1, "missing success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			d := newBusinessTestClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != "POST" || req.URL.Path != "/3rd/drive/api/v3/groups/7/files/batch/move" {
					t.Fatalf("unexpected request %s %s", req.Method, req.URL.Path)
				}
				if calls > tc.calls {
					t.Fatal("unexpected retry")
				}
				if calls == 2 && tc.wantErr == "" {
					return jsonHTTPResponse(req, 200, `{"result":"ok"}`), nil
				}
				return jsonHTTPResponse(req, tc.status, tc.body), nil
			}))
			err := d.batchMutation(context.Background(), 7, "move", map[string]interface{}{"fileids": []int64{9}})
			if calls != tc.calls || (err == nil) != (tc.wantErr == "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestBatchMutationCancellationStopsPendingRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	d := newBusinessTestClient(t, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		cancel()
		return jsonHTTPResponse(req, 403, `{"result":"fileTaskDuplicated"}`), nil
	}))
	err := d.batchMutation(ctx, 7, "delete", map[string]interface{}{"fileids": []int64{9}})
	if calls != 1 || !errors.Is(err, context.Canceled) {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
