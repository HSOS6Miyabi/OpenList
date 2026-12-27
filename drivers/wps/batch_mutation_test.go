package wps

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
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
		{"copy", `{"failed":{}}`, false},
		{"copy", `{"failed":null,"failed_count":null}`, true},
		{"move", `{"fileinfo":[{"result":null,"status":"","state":"moved","success":null,"code":null}]}`, true},
		{"recover", `{"fileinfo":[{"status":"recovered","state":"restored"}]}`, true},
		{"move", `{"fileinfo":[{"result":"moved","status":{}}]}`, false},
		{"move", `{"fileinfo":[{"result":"moved","state":500}]}`, false},
		{"move", `{"fileinfo":[{"result":"moved","status":false}]}`, false},
		{"move", `{"result":"ok","status":{}}`, false},
		{"move", `{"result":null}`, false},
		{"move", `{"result":""}`, false},
		{"copy", `{"fileinfo":[null]}`, false},
		{"copy", `{"fileinfo":123}`, false},
	} {
		fields, err := batchObject([]byte(tc.body))
		if err == nil {
			err = validateBatchFields(tc.action, fields)
		}
		if (err == nil) != tc.ok {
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
		{"pending with message", 403, `{"result":"fileTaskDuplicated","msg":"busy"}`, 2, ""},
		{"mixed pending 0", 403, `{"result":"fileTaskDuplicated","success":true}`, 1, "fileTaskDuplicated"},
		{"mixed pending 1", 403, `{"result":"fileTaskDuplicated","success":false}`, 1, "fileTaskDuplicated"},
		{"mixed pending 2", 403, `{"result":"fileTaskDuplicated","state":"succeeded"}`, 1, "fileTaskDuplicated"},
		{"mixed pending 3", 403, `{"result":"fileTaskDuplicated","fileinfo":[{"result":"ok"}]}`, 1, "fileTaskDuplicated"},
		{"mixed pending 4", 403, `{"result":"fileTaskDuplicated","fileinfo":{"success":false}}`, 1, "fileTaskDuplicated"},
		{"mixed pending 5", 403, `{"result":"fileTaskDuplicated","failed_count":1}`, 1, "fileTaskDuplicated"},
		{"mixed pending 6", 403, `{"result":"fileTaskDuplicated","data":{"status":"moved"}}`, 1, "fileTaskDuplicated"},
		{"mixed pending 7", 403, `{"result":"fileTaskDuplicated","msg":null}`, 1, "fileTaskDuplicated"},
		{"duplicate result", 403, `{"result":"ok","result":"fileTaskDuplicated"}`, 1, "duplicate"},
		{"escaped duplicate", 403, `{"resu\u006ct":"ok","result":"fileTaskDuplicated"}`, 1, "duplicate"},
		{"case duplicate", 403, `{"RESULT":"ok","result":"fileTaskDuplicated"}`, 1, "duplicate"},
		{"duplicate ack", 200, `{"result":"error","result":"ok"}`, 1, "duplicate"},
		{"duplicate item key", 200, `{"result":"ok","fileinfo":[{"state":"failed","state":"ok"}]}`, 1, "duplicate"},
		{"false success", 200, `{"result":"ok","success":false}`, 1, "unsuccessful"},
		{"trailing object", 403, `{"result":"fileTaskDuplicated"}{}`, 1, "trailing"},
		{"pending exhausted", 403, pending, 3, "fileTaskDuplicated"},
		{"wrong status", 400, pending, 1, "fileTaskDuplicated"},
		{"other rejection", 403, `{"result":"permissionDenied"}`, 1, "permissionDenied"},
		{"item rejection", 200, `{"result":"ok","fileinfo":{"result":"ok","state":"deleted"}}`, 1, "state"},
		{"item malformed non-string status", 200, `{"result":"ok","fileinfo":[{"result":"moved","status":{}}]}`, 1, "malformed status"},
		{"partial failed list no replay", 200, `{"result":"ok","failed":[9]}`, 1, "failed indicates failure"},
		{"partial failed_count no replay", 200, `{"result":"ok","failed_count":1}`, 1, "failed_count"},
		{"server 503 no replay", 503, `{"result":"serviceUnavailable","msg":"busy"}`, 1, "serviceUnavailable"},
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

func TestBatchTransportFailureDoesNotReplayProductionClient(t *testing.T) {
	// The production constructor reads application settings even when the
	// transport is replaced by a local stub.
	if conf.Conf == nil {
		conf.Conf = &conf.Config{}
		t.Cleanup(func() { conf.Conf = nil })
	}
	client := base.NewRestyClient()
	if client.RetryCount != 3 {
		t.Fatalf("expected production retry count 3, got %d", client.RetryCount)
	}
	d := &Wps{client: client}
	lost := errors.New("response lost after POST")
	for _, action := range []string{"move", "copy", "delete"} {
		t.Run(action, func(t *testing.T) {
			calls := 0
			client.SetTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				if calls > 1 {
					t.Fatal("transport error replayed batch mutation")
				}
				return nil, lost
			}))
			err := d.batchMutation(context.Background(), 7, action, map[string]interface{}{"fileids": []int64{9}})
			if calls != 1 || !errors.Is(err, lost) {
				t.Fatalf("calls=%d error=%v", calls, err)
			}
			if client.RetryCount != 3 || len(client.RetryConditions) != 0 {
				t.Fatal("batch mutation changed shared retry policy")
			}
		})
	}
}
