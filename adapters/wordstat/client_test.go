package wordstat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func TestWordstatContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, folder, request, response string
		args                                  []string
	}{
		{
			"top", "topRequests", "example-folder", `{"phrase":"\"!red boots\"","regions":["213"],"numPhrases":"50","folderId":"example-folder"}`,
			`{"totalCount":"12345678901234567","results":[{"phrase":"red boots","count":"10"}],"associations":[{"phrase":"shoes","count":"5"}]}`,
			[]string{"top", `"!red boots"`, "213", "50"},
		},
		{
			"daily", "dynamics", "", `{"phrase":"boots","period":"PERIOD_DAILY","fromDate":"2024-02-02T00:00:00Z","toDate":"2024-03-02T00:00:00Z"}`,
			`{"results":[{"date":"2024-02-24T00:00:00Z","count":"10","share":"0.001"}]}`,
			[]string{"trend", "boots", "all", "day"},
		},
		{
			"weekly", "dynamics", "", `{"phrase":"boots","regions":["2"],"period":"PERIOD_WEEKLY","fromDate":"2023-12-04T00:00:00Z","toDate":"2024-02-25T00:00:00Z"}`,
			`{"results":[{"date":"2024-02-19T00:00:00Z","count":"10","share":0.001}]}`,
			[]string{"trend", "boots", "2", "week"},
		},
		{
			"monthly", "dynamics", "", `{"phrase":"boots","period":"PERIOD_MONTHLY","fromDate":"2023-03-01T00:00:00Z","toDate":"2024-02-29T00:00:00Z"}`,
			`{"results":[{"date":"2024-02-01T00:00:00Z","count":10}]}`,
			[]string{"trend", "boots", "all", "month"},
		},
		{
			"regions", "regions", "", `{"phrase":"boots","region":"REGION_ALL"}`,
			`{"results":[{"region":"213","count":"10","share":0.031,"affinityIndex":"135.5"}]}`,
			[]string{"regions", "boots"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2024, 3, 3, 16, 0, 0, 0, time.UTC)
			q, err := Parse(tc.args, now)
			if err != nil {
				t.Fatal(err)
			}
			c, err := New("synthetic-credential", tc.folder)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			c.http.Transport = transport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != http.MethodPost || r.URL.String() != "https://searchapi.api.cloud.yandex.net/v2/wordstat/"+tc.path ||
					r.Header.Get("Authorization") != "Api-Key synthetic-credential" || r.Header.Get("Content-Type") != "application/json" {
					t.Fatal("wrong endpoint, content type or authorization")
				}
				if _, ok := r.Context().Deadline(); !ok {
					t.Fatal("no timeout")
				}
				var got, want map[string]any
				if json.NewDecoder(r.Body).Decode(&got) != nil || json.Unmarshal([]byte(tc.request), &want) != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("unexpected payload: %v", got)
				}
				return response(200, tc.response), nil
			})
			s, err := c.Lookup(t.Context(), q)
			if err != nil || calls != 1 || len(s.Results) != 1 || s.Results[0].Count != "10" {
				t.Fatalf("lookup: %+v, %v, %d calls", s, err, calls)
			}
			if tc.name == "top" && (s.Total != "12345678901234567" || len(s.Associations) != 1 || s.Associations[0].Count != "5") {
				t.Fatal("lost precision or merged associations into results")
			}
		})
	}
}

func TestNoRetryRedirectOrSensitiveDiagnostics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		want   string
	}{
		{0, "connection"},
		{307, "failed"},
		{400, "phrase"},
		{401, "yc.search-api.execute"},
		{402, "billing"},
		{403, "search-api.webSearch.user"},
		{429, "quota"},
		{503, "later"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			c, err := New("synthetic-credential", "example-folder")
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			c.http.Transport = transport(func(*http.Request) (*http.Response, error) {
				calls++
				if tc.status == 0 {
					return nil, errors.New("synthetic-credential")
				}
				r := response(tc.status, `{"message":"synthetic-credential example-folder"}`)
				r.Header.Set("Location", "https://another.invalid/")
				return r, nil
			})
			q, _ := Parse([]string{"regions", "query"}, time.Time{})
			_, err = c.Lookup(t.Context(), q)
			if calls != 1 || err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "synthetic-credential") || strings.Contains(err.Error(), "example-folder") {
				t.Fatalf("unsafe failure: %d calls, %v", calls, err)
			}
		})
	}
}

func TestWordstatMissingCountsAreNotZero(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"totalCount":0,"results":[{"phrase":"boots"}]}`,
		`{"totalCount":0,"results":[{"phrase":"boots","count":"-1"}]}`,
		`{"totalCount":"1","results":[{"phrase":"synthetic-\u0063redential","count":1}]}`,
		`{"totalCount":0}{}`, `{}`, `{"totalCount":0}` + strings.Repeat(" ", maxResponse),
	} {
		c, err := New("synthetic-credential", "")
		if err != nil {
			t.Fatal(err)
		}
		c.http.Transport = transport(func(*http.Request) (*http.Response, error) { return response(200, raw), nil })
		q, _ := Parse([]string{"top", "boots", "all", "1"}, time.Time{})
		if _, err := c.Lookup(context.Background(), q); err == nil {
			t.Fatal("accepted unusable statistics")
		}
	}
}
