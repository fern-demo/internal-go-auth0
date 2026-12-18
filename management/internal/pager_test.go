package internal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/auth0/go-auth0/v3/management/core"
)

type TestPageResponse struct {
	Items []TestPageItem `json:"items"`
	Next  string         `json:"next"`
}

type TestPageItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func TestPager(t *testing.T) {
	tests := []struct {
		description string
		givePages   []TestPageResponse
		giveCursor  string
		wantItems   []TestPageItem
		wantError   error
	}{
		{
			description: "handles multiple pages successfully",
			givePages: []TestPageResponse{
				{
					Items: []TestPageItem{{ID: "1", Name: "First"}},
					Next:  "abc",
				},
				{
					Items: []TestPageItem{{ID: "2", Name: "Second"}},
					Next:  "def",
				},
				{
					Items: []TestPageItem{{ID: "3", Name: "Third"}},
					Next:  "",
				},
			},
			wantItems: []TestPageItem{
				{ID: "1", Name: "First"},
				{ID: "2", Name: "Second"},
				{ID: "3", Name: "Third"},
			},
		},
		{
			description: "handles empty response",
			givePages: []TestPageResponse{
				{
					Items: []TestPageItem{},
					Next:  "",
				},
			},
			wantItems: nil,
		},
		{
			description: "handles single page",
			givePages: []TestPageResponse{
				{
					Items: []TestPageItem{{ID: "1", Name: "Only"}},
					Next:  "",
				},
			},
			wantItems: []TestPageItem{
				{ID: "1", Name: "Only"},
			},
		},
		{
			description: "handles initial cursor",
			giveCursor:  "abc",
			givePages: []TestPageResponse{
				{
					Items: []TestPageItem{{ID: "1", Name: "First"}},
					Next:  "",
				},
			},
			wantItems: []TestPageItem{
				{ID: "1", Name: "First"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			var pageIndex int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if pageIndex >= len(tt.givePages) {
					t.Fatal("requested more pages than available")
				}
				if pageIndex > 0 {
					assert.Equal(t, tt.givePages[pageIndex-1].Next, r.URL.Query().Get("cursor"))
				}
				require.NoError(t, json.NewEncoder(w).Encode(tt.givePages[pageIndex]))
				pageIndex++
			}))
			defer server.Close()

			caller := NewCaller(
				&CallerParams{
					Client: server.Client(),
				},
			)
			pager := NewCursorPager(
				caller,
				func(request *core.PageRequest[*string]) *CallParams {
					url := server.URL
					if request.Cursor != nil {
						url += "?cursor=" + *request.Cursor
					}
					return &CallParams{
						URL:      url,
						Method:   http.MethodGet,
						Response: request.Response,
					}
				},
				func(response *TestPageResponse) *core.PageResponse[*string, *TestPageItem, *TestPageResponse] {
					var items []*TestPageItem
					for _, item := range response.Items {
						itemCopy := item
						items = append(items, &itemCopy)
					}
					var next *string
					if response.Next != "" {
						next = &response.Next
					}
					return &core.PageResponse[*string, *TestPageItem, *TestPageResponse]{
						Results:  items,
						Response: response,
						Next:     next,
						Done:     response.Next == "",
					}
				},
			)

			page, err := pager.GetPage(context.Background(), &tt.giveCursor)
			if tt.wantError != nil {
				assert.Equal(t, tt.wantError, err)
				return
			}
			require.NoError(t, err)

			require.NotNil(t, page.Response)
			if len(tt.givePages) > 0 {
				assert.Equal(t, tt.givePages[0].Items, page.Response.Items)
				assert.Equal(t, tt.givePages[0].Next, page.Response.Next)
			}

			var items []TestPageItem
			iter := page.Iterator()
			for iter.Next(context.Background()) {
				item := iter.Current()
				items = append(items, TestPageItem{
					ID:   item.ID,
					Name: item.Name,
				})
			}
			require.NoError(t, iter.Err())
			assert.Equal(t, tt.wantItems, items)
		})
	}
}

func TestOffsetPagerContinuation(t *testing.T) {
	type response struct {
		Items           []int
		Done            bool
		ContinueOnEmpty bool
	}
	tests := []struct {
		name      string
		pages     []response
		wantItems []int
		wantError bool
	}{
		{
			name:      "returns terminal page items without another request",
			pages:     []response{{Items: []int{1, 2}, Done: true}},
			wantItems: []int{1, 2},
		},
		{
			name:      "stops at the legacy empty page when no continuation is set",
			pages:     []response{{Items: []int{1}}, {}},
			wantItems: []int{1},
		},
		{
			name:      "honors an explicit continuation through empty pages",
			pages:     []response{{ContinueOnEmpty: true}, {Items: []int{1}}, {ContinueOnEmpty: true}, {Items: []int{2}, Done: true}},
			wantItems: []int{1, 2},
		},
		{
			name:      "propagates a request error after an empty page",
			pages:     []response{{ContinueOnEmpty: true}},
			wantError: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests := make(chan string, len(tt.pages)+1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.URL.Path
				index := len(requests) - 1
				if index >= len(tt.pages) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				assert.NoError(t, json.NewEncoder(w).Encode(tt.pages[index]))
			}))
			defer server.Close()

			pager := NewOffsetPager(
				NewCaller(&CallerParams{Client: server.Client()}),
				func(request *core.PageRequest[int]) *CallParams {
					return &CallParams{
						URL:      server.URL,
						Method:   http.MethodGet,
						Response: request.Response,
					}
				},
				func(result *response) *core.PageResponse[int, int, *response] {
					return &core.PageResponse[int, int, *response]{
						Results:         result.Items,
						Response:        result,
						Done:            result.Done,
						ContinueOnEmpty: result.ContinueOnEmpty,
					}
				},
			)
			ctx := context.Background()
			page, err := pager.GetPage(ctx, 0)
			require.NoError(t, err)
			var items []int
			iterator := page.Iterator()
			for iterator.Next(ctx) {
				items = append(items, iterator.Current())
			}
			assert.Equal(t, tt.wantItems, items)
			if tt.wantError {
				require.Error(t, iterator.Err())
				assert.Len(t, requests, len(tt.pages)+1)
			} else {
				require.NoError(t, iterator.Err())
				assert.Len(t, requests, len(tt.pages))
			}
		})
	}
}
