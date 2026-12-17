package composio

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNotionImportsSimpleTablesAcrossPages(t *testing.T) {
	var pages int
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		var proxy proxyRequest
		if err := json.NewDecoder(request.Body).Decode(&proxy); err != nil {
			t.Error(err)
			response.WriteHeader(http.StatusBadRequest)
			return
		}
		var data string
		switch proxy.Endpoint {
		case "/v1/blocks/page/children":
			data = `{"results":[{"id":"table","type":"table","has_children":true,"table":{"table_width":2,"has_column_header":true}}],"has_more":false}`
		case "/v1/blocks/table/children":
			pages++
			if pages == 1 {
				data = `{"results":[{"id":"header","type":"table_row","table_row":{"cells":[[{"plain_text":"Name"}],[{"plain_text":"Details"}]]}},{"id":"first","type":"table_row","table_row":{"cells":[[{"plain_text":"A|B"}],[{"plain_text":"first\nsecond"}]]}}],"has_more":true,"next_cursor":"next"}`
			} else {
				if proxyQueryParam(proxy.Parameters, "start_cursor") != "next" {
					t.Error("table continuation cursor was not forwarded")
				}
				data = `{"results":[{"id":"second","type":"table_row","table_row":{"cells":[[{"plain_text":"Final "},{"plain_text":"row"}],[]]}}],"has_more":false}`
			}
		default:
			t.Errorf("unexpected endpoint %s", proxy.Endpoint)
			response.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(response).Encode(proxyResponse{Status: http.StatusOK, Data: json.RawMessage(data)})
	}))
	defer server.Close()
	client, err := newTestClient(Config{BaseURL: server.URL, APIKey: "test-key", HTTPClient: server.Client(), RetryLimit: -1})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.GetNotionPage(t.Context(), "notion-account", NotionResource{ID: "page", Kind: "notion_page", Title: "Table"})
	if err != nil {
		t.Fatal(err)
	}
	want := "| Name | Details |\n| --- | --- |\n| A\\|B | first<br>second |\n| Final row |  |"
	if !strings.Contains(snapshot.Markdown, want) || pages != 2 {
		t.Fatalf("table = %q, pages=%d", snapshot.Markdown, pages)
	}
	documents, err := RenderNotionDocumentsWithLimits(NotionIdentity{BotID: "bot", WorkspaceName: "Workspace"}, []NotionSnapshot{snapshot}, DefaultAppImportLimits())
	if err != nil || len(documents) != 1 || !strings.Contains(string(documents[0].Markdown), want) {
		t.Fatalf("table import = %+v, %v", documents, err)
	}
}

func TestNotionTableWithoutHeadersKeepsFirstDataRow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		var proxy proxyRequest
		if err := json.NewDecoder(request.Body).Decode(&proxy); err != nil {
			t.Error(err)
			return
		}
		data := `{"results":[{"id":"empty","type":"table","has_children":false,"table":{"table_width":2}},{"id":"table","type":"table","has_children":true,"table":{"table_width":2,"has_column_header":false}}],"has_more":false}`
		if proxy.Endpoint == "/v1/blocks/table/children" {
			data = `{"results":[{"id":"row","type":"table_row","table_row":{"cells":[[{"plain_text":"First"}],[{"plain_text":"Value"}]]}}],"has_more":false}`
		} else if proxy.Endpoint != "/v1/blocks/page/children" {
			t.Errorf("unexpected child request for %s", proxy.Endpoint)
			response.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(response).Encode(proxyResponse{Status: http.StatusOK, Data: json.RawMessage(data)})
	}))
	defer server.Close()
	client, err := newTestClient(Config{BaseURL: server.URL, APIKey: "test-key", HTTPClient: server.Client(), RetryLimit: -1})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.GetNotionPage(t.Context(), "notion-account", NotionResource{ID: "page", Kind: "notion_page"})
	if err != nil || !strings.Contains(snapshot.Markdown, "|  |  |\n| --- | --- |\n| First | Value |") {
		t.Fatalf("headerless table = %q, %v", snapshot.Markdown, err)
	}
}
