package wps

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/go-resty/resty/v2"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonHTTPResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func newBusinessTestClient(t *testing.T, transport http.RoundTripper) *Wps {
	t.Helper()
	return &Wps{
		Addition: Addition{Cookie: "session=test", Mode: "Business"},
		login:    &loginState{CompanyID: 12345, IsCompanyAccount: true},
		client:   resty.New().SetTransport(transport),
	}
}

func TestGetTeamGroupsPaginatesAndDeduplicates(t *testing.T) {
	firstPage := make([]teamGroup, teamGroupsPageSize)
	for i := range firstPage {
		firstPage[i] = teamGroup{
			ID:        int64(i + 1),
			CompanyID: 12345,
			Name:      fmt.Sprintf("team-%d", i+1),
			Type:      "normal",
			GroupType: "corpnormal",
		}
	}

	var offsets []string
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "365.kdocs.cn" || req.URL.Path != "/3rd/drive/api/v5/groups" {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL)
		}
		query := req.URL.Query()
		if got := req.Header.Get("Cookie"); got != "session=test" {
			t.Errorf("Cookie = %q, want session cookie", got)
		}
		if got := query.Get("companyid"); got != "12345" {
			t.Errorf("companyid = %q, want 12345", got)
		}
		if got := query.Get("with_external_type"); got != "true" {
			t.Errorf("with_external_type = %q, want true", got)
		}
		if got := query.Get("count"); got != strconv.Itoa(teamGroupsPageSize) {
			t.Errorf("count = %q, want %d", got, teamGroupsPageSize)
		}
		offset := query.Get("offset")
		offsets = append(offsets, offset)

		var groups []teamGroup
		switch offset {
		case "0":
			groups = firstPage
		case strconv.Itoa(teamGroupsPageSize):
			// ID 100 was already returned on the previous page.
			groups = []teamGroup{
				{ID: 100, CompanyID: 12345, Name: "duplicate", Type: "normal", GroupType: "corpnormal"},
				{ID: 101, CompanyID: 12345, Name: "team-101", Type: "normal", GroupType: "corpnormal"},
				{ID: 103, CompanyID: 12345, Name: "team-103", Type: "normal", GroupType: "corpnormal"},
			}
		case "103":
			groups = []teamGroup{}
		default:
			t.Fatalf("unexpected offset %q", offset)
		}
		body, err := json.Marshal(map[string]any{"result": "ok", "groups": groups})
		if err != nil {
			t.Fatal(err)
		}
		return jsonHTTPResponse(req, http.StatusOK, string(body)), nil
	})

	d := newBusinessTestClient(t, transport)
	groups, err := d.getTeamGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"0", "100", "103"}; !reflect.DeepEqual(offsets, want) {
		t.Fatalf("offsets = %v, want %v", offsets, want)
	}
	if len(groups) != teamGroupsPageSize+2 {
		t.Fatalf("len(groups) = %d, want %d", len(groups), teamGroupsPageSize+2)
	}
	for i := 0; i < teamGroupsPageSize; i++ {
		want := Group{CompanyID: 12345, GroupID: int64(i + 1), Name: fmt.Sprintf("team-%d", i+1), Type: "corpnormal"}
		if groups[i] != want {
			t.Fatalf("groups[%d] = %+v, want %+v", i, groups[i], want)
		}
	}
	if last := groups[len(groups)-1]; last.GroupID != 103 || last.Name != "team-103" {
		t.Fatalf("last group = %+v, want team-103", last)
	}
}

func TestGetTeamGroupsReturnsAPIError(t *testing.T) {
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonHTTPResponse(req, http.StatusForbidden, `{"result":"InvalidArgument","msg":"请求参数错误"}`), nil
	})
	d := newBusinessTestClient(t, transport)
	groups, err := d.getTeamGroups(context.Background())
	if err == nil {
		t.Fatal("getTeamGroups() succeeded, want an error")
	}
	if groups != nil {
		t.Fatalf("groups = %v, want nil on error", groups)
	}
	if !strings.Contains(err.Error(), "InvalidArgument") || !strings.Contains(err.Error(), "请求参数错误") {
		t.Fatalf("error = %q, want API result and message", err)
	}
}

func TestGetGroupsBusinessIncludesTeamDocuments(t *testing.T) {
	var privateCalls, teamCalls int
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Host != "365.kdocs.cn" {
			t.Errorf("unexpected request: %s %s", req.Method, req.URL)
		}
		switch req.URL.Path {
		case "/3rd/plus/groups/v1/companies/12345/users/self/groups/private":
			privateCalls++
			return jsonHTTPResponse(req, http.StatusOK, `{"groups":[
				{"company_id":12345,"group_id":1,"name":"我的企业文档","type":"corpspecial"},
				{"company_id":12345,"group_id":2,"name":"自动备份","type":"corptmp"}
			]}`), nil
		case "/3rd/drive/api/v5/groups":
			teamCalls++
			if got := req.URL.Query().Get("offset"); got != "0" {
				return jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","groups":[]}`), nil
			}
			return jsonHTTPResponse(req, http.StatusOK, `{"result":"ok","groups":[
				{"id":2,"corpid":12345,"name":"duplicate private id","type":"normal","group_type":"corpnormal"},
				{"id":10,"corpid":12345,"name":"MoeTeam","type":"normal","group_type":"corpnormal"},
				{"id":11,"corpid":12345,"name":"数据集","type":"normal"}
			]}`), nil
		default:
			t.Fatalf("unexpected path: %s", req.URL.Path)
			return nil, nil
		}
	})

	d := newBusinessTestClient(t, transport)
	groups, err := d.getGroups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Group{
		{CompanyID: 12345, GroupID: 1, Name: "我的企业文档", Type: "corpspecial"},
		{CompanyID: 12345, GroupID: 2, Name: "自动备份", Type: "corptmp"},
		{CompanyID: 12345, GroupID: 10, Name: "MoeTeam", Type: "corpnormal"},
		{CompanyID: 12345, GroupID: 11, Name: "数据集", Type: "normal"},
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("getGroups() = %+v, want %+v", groups, want)
	}
	if privateCalls != 1 {
		t.Errorf("private endpoint calls = %d, want 1", privateCalls)
	}
	// One page with results and one empty page that terminates pagination.
	if teamCalls != 2 {
		t.Errorf("team endpoint calls = %d, want 2", teamCalls)
	}
}
