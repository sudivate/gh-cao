package simulator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func gatewayRequest(t *testing.T, api *GatewayAPI, method, endpoint, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), method, endpoint, strings.NewReader(body))
	request.Header.Set("Authorization", token)
	request.Header.Set("Accept", "application/vnd.github.raw+json")
	response := httptest.NewRecorder()
	api.ServeHTTP(response, request)
	return response
}

func TestGatewayAPIImmutableWorkflowDiscovery(t *testing.T) {
	name := ".github/workflows/test.lock.yml"
	original := []byte("name: original\n")
	api, err := NewGatewayAPI(map[string][]byte{name: original})
	if err != nil {
		t.Fatal(err)
	}
	original[0] = 'X'
	if err := api.Publish(strings.Repeat("b", 40), map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	old := gatewayRequest(t, api, http.MethodGet, gatewayRepositoryPath+"/contents/"+name+"?ref="+strings.Repeat("a", 40),
		"token "+gatewayReceivingToken, "")
	if old.Code != 200 || old.Body.String() != "name: original\n" {
		t.Fatal("publishing a new head mutated a pinned workflow")
	}
	current := gatewayRequest(t, api, http.MethodGet, "/api/v3"+gatewayRepositoryPath+"/contents/.github/workflows?ref="+strings.Repeat("b", 40),
		"token "+gatewayReceivingToken, "")
	if current.Code != 200 || current.Body.String() != "[]\n" {
		t.Fatal("empty workflow directory or enterprise API prefix not supported")
	}
	if err := api.Publish(strings.Repeat("a", 40), map[string][]byte{name: []byte("changed")}); err == nil {
		t.Fatal("existing commit was mutable")
	}
	for _, files := range []map[string][]byte{
		{"../test.lock.yml": []byte("invalid")},
		{".github/workflows/../test.lock.yml": []byte("invalid")},
		{name: make([]byte, (8<<20)+1)},
	} {
		if _, err := NewGatewayAPI(files); err == nil {
			t.Fatal("invalid or oversized workflow fixture accepted")
		}
	}
}

func TestGatewayAPIScopedRolesAndDispatch(t *testing.T) {
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, method, endpoint, token, body string
		status                              int
	}{
		{"no_credentials", "GET", "/repositories/1001", "", "", 401},
		{"invalid_auth_scheme", "GET", "/repositories/1001", "Basic " + gatewayReceivingToken, "", 401},
		{"unknown_repository", "GET", "/repositories/9999", "token " + gatewayReceivingToken, "", 404},
		{"unknown_route", "GET", gatewayRepositoryPath + "/unknown", "token " + gatewayReceivingToken, "", 404},
		{"unscoped_mint", "POST", "/app/installations/1/access_tokens", "Bearer synthetic-app-jwt", `{}`, 422},
		{"wrong_repository_mint", "POST", "/app/installations/1/access_tokens", "Bearer synthetic-app-jwt", `{"repository_ids":[9999]}`, 422},
		{"scoped_mint", "POST", "/app/installations/2/access_tokens", "Bearer synthetic-app-jwt", `{"repository_ids":[1001]}`, 200},
		{"receiver_cannot_write", "POST", gatewayRepositoryPath + "/dispatches", "token " + gatewayReceivingToken, `{"event_type":"test","client_payload":{}}`, 403},
		{"invalid_dispatch", "POST", gatewayRepositoryPath + "/dispatches", "token " + gatewayDispatchToken, `{"event_type":"test","extra":true}`, 422},
		{"oversized_dispatch", "POST", gatewayRepositoryPath + "/dispatches", "token " + gatewayDispatchToken, strings.Repeat(" ", 65536), 413},
		{"dispatch", "POST", gatewayRepositoryPath + "/dispatches", "token " + gatewayDispatchToken, `{"event_type":"test","client_payload":{"synthetic":true}}`, 204},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := gatewayRequest(t, api, test.method, test.endpoint, test.token, test.body)
			if response.Code != test.status {
				t.Fatalf("status=%d want=%d", response.Code, test.status)
			}
		})
	}
	dispatches := api.Dispatches()
	if len(dispatches) != 1 || dispatches[0].EventType != "test" ||
		!bytes.Contains(dispatches[0].Payload, []byte(`"synthetic":true`)) {
		t.Fatal("accepted dispatch was not recorded")
	}
	dispatches[0].Payload[0] = 'X'
	if api.Dispatches()[0].Payload[0] != '{' {
		t.Fatal("dispatch observations exposed mutable simulator state")
	}
	if api.Stats().TokenMints != 1 {
		t.Fatal("invalid token mints were accepted")
	}
}

func TestGatewayAPIFixtureCapacity(t *testing.T) {
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < 8; i++ {
		if err := api.Publish(fmt.Sprintf("%040x", i), nil); err != nil {
			t.Fatal("valid revision within fixture capacity rejected", err)
		}
	}
	if err := api.Publish(fmt.Sprintf("%040x", 8), nil); err == nil {
		t.Fatal("ninth revision exceeded the fixture bound")
	}
	if err := api.Publish(fmt.Sprintf("%040x", 7), nil); err != nil {
		t.Fatal("unchanged revision incorrectly consumed capacity", err)
	}
	files := map[string][]byte{
		".github/workflows/one.lock.yml": make([]byte, 8<<20),
		".github/workflows/two.lock.yml": make([]byte, 8<<20),
	}
	if _, err := NewGatewayAPI(files); err != nil {
		t.Fatal("exact 16 MiB fixture budget was rejected", err)
	}
	files[".github/workflows/three.lock.yml"] = []byte("overflow")
	if _, err := NewGatewayAPI(files); err == nil {
		t.Fatal("fixture above the 16 MiB budget was accepted")
	}
	for i := range 129 {
		response := gatewayRequest(t, api, "POST", gatewayRepositoryPath+"/dispatches",
			"token "+gatewayDispatchToken, `{"event_type":"test","client_payload":{}}`)
		want := 204
		if i == 128 {
			want = 503
		}
		if response.Code != want {
			t.Fatalf("dispatch %d status=%d want=%d", i, response.Code, want)
		}
	}
	if len(api.Dispatches()) != 128 {
		t.Fatal("dispatch observations exceeded their retained bound")
	}
}

func TestGatewayAPILabelRemoval(t *testing.T) {
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.SeedLabels(7, "run", "Needs Triage"); err != nil {
		t.Fatal(err)
	}
	receiver, dispatcher := "token "+gatewayReceivingToken, "token "+gatewayDispatchToken
	base := gatewayRepositoryPath + "/issues/"
	for _, test := range []struct {
		name, method, endpoint, token string
		status                        int
	}{
		{"dispatch_role_refused", "DELETE", base + "7/labels/run", dispatcher, 403},
		{"anonymous", "DELETE", base + "7/labels/run", "", 401},
		{"unknown_item", "DELETE", base + "8/labels/run", receiver, 404},
		{"malformed_number", "DELETE", base + "x/labels/run", receiver, 404},
		{"unapplied_label", "DELETE", base + "7/labels/other", receiver, 404},
		{"wrong_method", "PUT", base + "7/labels/run", receiver, 404},
		{"removed_case_insensitive_escaped", "DELETE", "/api/v3" + base + "7/labels/needs%20triage", receiver, 200},
		{"already_removed", "DELETE", base + "7/labels/needs%20triage", receiver, 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := gatewayRequest(t, api, test.method, test.endpoint, test.token, "").Code; got != test.status {
				t.Fatalf("status=%d want=%d", got, test.status)
			}
		})
	}
	removals := api.LabelRemovals()
	if len(removals) != 1 || removals[0] != (GatewayLabelRemoval{Number: 7, Label: "Needs Triage"}) {
		t.Fatalf("removals=%+v", removals)
	}
	response := gatewayRequest(t, api, "DELETE", base+"7/labels/run", receiver, "")
	var remaining []map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &remaining); err != nil || len(remaining) != 0 || response.Body.String() != "[]\n" {
		t.Fatalf("remaining labels=%q err=%v", response.Body.String(), err)
	}
	if response.Header().Get("X-RateLimit-Remaining") == "" {
		t.Fatal("label removal omitted GitHub rate-limit headers")
	}
}

func TestGatewayAPILabelRemainingShapeAndBounds(t *testing.T) {
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.SeedLabels(1, "a", "b"); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequestWithContext(t.Context(), "DELETE", gatewayRepositoryPath+"/issues/1/labels/a", nil)
	request.Header.Set("Authorization", "Bearer "+gatewayReceivingToken)
	request.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	response := httptest.NewRecorder()
	api.ServeHTTP(response, request)
	var remaining []struct {
		ID      int64  `json:"id"`
		NodeID  string `json:"node_id"`
		Name    string `json:"name"`
		Color   string `json:"color"`
		Default bool   `json:"default"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &remaining); err != nil || len(remaining) != 1 ||
		remaining[0].Name != "b" || remaining[0].ID == 0 || remaining[0].NodeID == "" || len(remaining[0].Color) != 6 {
		t.Fatalf("remaining labels=%q err=%v", response.Body.String(), err)
	}
	if got := api.LabelRemovals(); len(got) != 1 || got[0].APIVersion != "2026-03-10" {
		t.Fatalf("removals=%+v", got)
	}
	for _, invalid := range [][]string{{""}, {"a", "A"}, {strings.Repeat("x", 51)}, {" padded"}} {
		if api.SeedLabels(2, invalid...) == nil {
			t.Fatalf("invalid labels %q accepted", invalid)
		}
	}
	if api.SeedLabels(0, "a") == nil || api.SeedLabels(2, make([]string, 101)...) == nil {
		t.Fatal("invalid item accepted")
	}
	for i := int64(2); i <= 64; i++ {
		if err := api.SeedLabels(i, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if api.SeedLabels(65, "x") == nil {
		t.Fatal("label item capacity not enforced")
	}
	if api.SeedLabels(64, "y") != nil {
		t.Fatal("reseeding an existing item consumed capacity")
	}
	for i := range 130 {
		if err := api.SeedLabels(10, "r"); err != nil {
			t.Fatal(err)
		}
		want := 200
		if i >= 127 { // one removal was already recorded above
			want = 503
		}
		if got := gatewayRequest(t, api, "DELETE", gatewayRepositoryPath+"/issues/10/labels/r", "token "+gatewayReceivingToken, "").Code; got != want {
			t.Fatalf("removal %d status=%d want=%d", i, got, want)
		}
	}
}

func TestGatewayAPIInstallationIssueWriteSeparation(t *testing.T) {
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"1": true, "2": false} {
		response := gatewayRequest(t, api, "GET", "/app/installations/"+id, "Bearer synthetic-app-jwt", "")
		var installation struct {
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &installation); err != nil ||
			(installation.Permissions["issues"] == "write") != want {
			t.Fatalf("installation %s permissions=%v err=%v", id, installation.Permissions, err)
		}
	}
}
