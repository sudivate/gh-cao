package simulator

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func gatewayWorkflowAPI(t *testing.T, lock string) *GatewayAPI {
	t.Helper()
	api, err := NewGatewayAPI(map[string][]byte{".github/workflows/test.lock.yml": []byte(lock)})
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func gatewayVersioned(t *testing.T, api *GatewayAPI, endpoint, token, version, body string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://simulator.invalid"+endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", token)
	if version != "" {
		request.Header.Set("X-GitHub-Api-Version", version)
	}
	recorder := httptest.NewRecorder()
	api.ServeHTTP(recorder, request)
	var decoded map[string]any
	_ = json.Unmarshal(recorder.Body.Bytes(), &decoded)
	return recorder.Code, decoded
}

func gatewayJWT(issuer string) string {
	encode := func(value string) string { return base64.RawURLEncoding.EncodeToString([]byte(value)) }
	return "Bearer " + encode(`{"alg":"RS256"}`) + "." + encode(`{"iss":`+issuer+`}`) + ".signature"
}

func TestGatewayAPIAppIdentity(t *testing.T) {
	api := gatewayWorkflowAPI(t, "on: workflow_dispatch\n")
	for _, test := range []struct {
		name, authorization string
		status              int
	}{
		{"missing", "", 401}, {"installation_token", "token " + gatewayReceivingToken, 401},
		{"malformed", "Bearer synthetic-app-jwt", 401}, {"unknown_app", gatewayJWT("7"), 401},
	} {
		if response := gatewayRequest(t, api, "GET", "/api/v3/app", test.authorization, ""); response.Code != test.status {
			t.Fatalf("%s: status=%d want=%d", test.name, response.Code, test.status)
		}
	}
	for id, wantEvents := range map[string]int{"1": 4, "2": 0} {
		response := gatewayRequest(t, api, "GET", "/app", gatewayJWT(id), "")
		var app struct {
			ID          int               `json:"id"`
			Permissions map[string]string `json:"permissions"`
			Events      []string          `json:"events"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &app) != nil || app.Events == nil || len(app.Events) != wantEvents {
			t.Fatalf("app %s identity=%d %s", id, response.Code, response.Body.String())
		}
		write := app.Permissions["actions"] == "write" && app.Permissions["contents"] == "write"
		if write != (id == "2") || response.Header().Get("X-RateLimit-Resource") == "" {
			t.Fatalf("app %s permissions or rate headers wrong: %v", id, app.Permissions)
		}
	}
	if response := gatewayRequest(t, api, "POST", "/app", gatewayJWT("1"), ""); response.Code != 404 {
		t.Fatalf("unsupported method status=%d", response.Code)
	}
}

func TestGatewayAPIWorkflowDispatch(t *testing.T) {
	endpoint := gatewayRepositoryPath + "/actions/workflows/test.lock.yml/dispatches"
	dispatch, receive := "token "+gatewayDispatchToken, "token "+gatewayReceivingToken
	inputs := make([]string, 26)
	for i := range inputs {
		inputs[i] = `"k` + string(rune('a'+i)) + `":"v"`
	}
	for _, test := range []struct {
		name, lock, endpoint, token, version, body string
		status                                     int
	}{
		{"receiver_cannot_write", "on: workflow_dispatch", endpoint, receive, "", `{"ref":"main"}`, 403},
		{"unknown_workflow", "on: workflow_dispatch", strings.Replace(endpoint, "test", "other", 1), dispatch, "", `{"ref":"main"}`, 404},
		{"numeric_workflow_unsupported", "on: workflow_dispatch", strings.Replace(endpoint, "test.lock.yml", "12345", 1), dispatch, "", `{"ref":"main"}`, 404},
		{"missing_ref", "on: workflow_dispatch", endpoint, dispatch, "", `{"inputs":{}}`, 422},
		{"unknown_field", "on: workflow_dispatch", endpoint, dispatch, "", `{"ref":"main","extra":1}`, 422},
		{"unknown_ref", "on: workflow_dispatch", endpoint, dispatch, "", `{"ref":"feature"}`, 422},
		{"nested_input", "on: workflow_dispatch", endpoint, dispatch, "", `{"ref":"main","inputs":{"a":{"b":1}}}`, 422},
		{"too_many_inputs", "on: workflow_dispatch", endpoint, dispatch, "", `{"ref":"main","inputs":{` + strings.Join(inputs, ",") + `}}`, 422},
		{"no_dispatch_trigger", "on: push\n", endpoint, dispatch, "", `{"ref":"main"}`, 422},
		{"oversized", "on: workflow_dispatch", endpoint, dispatch, "", strings.Repeat(" ", 65536), 413},
		{"legacy_no_content", "on: workflow_dispatch", endpoint, dispatch, "2022-11-28", `{"ref":"main","inputs":{"a":"1","b":2,"c":true}}`, 204},
		{"explicit_run_details", "on: workflow_dispatch", endpoint, dispatch, "2022-11-28", `{"ref":"refs/heads/main","return_run_details":true}`, 200},
		{"current_version_run_details", "on: workflow_dispatch", endpoint, dispatch, gatewayRunDetailsVersion, `{"ref":"main"}`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			api := gatewayWorkflowAPI(t, test.lock)
			status, body := gatewayVersioned(t, api, test.endpoint, test.token, test.version, test.body)
			if status != test.status {
				t.Fatalf("status=%d want=%d", status, test.status)
			}
			if status == 422 && (body["message"] == "" || body["status"] != "422") {
				t.Fatalf("validation error is not GitHub-shaped: %v", body)
			}
			if status == 200 {
				id, _ := body["workflow_run_id"].(float64)
				suffix := "/actions/runs/" + strconv.FormatInt(int64(id), 10)
				if id <= gatewayRunIDBase || !strings.HasSuffix(body["run_url"].(string), suffix) ||
					!strings.HasSuffix(body["html_url"].(string), suffix) {
					t.Fatalf("run details malformed: %v", body)
				}
			}
			accepted := status == 200 || status == 204
			if got := api.Dispatches(); accepted != (len(got) == 1) ||
				accepted && (got[0].Workflow != "test.lock.yml" || got[0].RunID <= 0) {
				t.Fatalf("recorded dispatches=%v accepted=%v", got, accepted)
			}
		})
	}
}

func TestGatewayRunSequenceDeterministicAndMonotonic(t *testing.T) {
	var a, b gatewayRunSequence
	last := int64(0)
	for range 200 {
		x, y := a.next(), b.next()
		if x != y || x <= last {
			t.Fatalf("sequence not reproducible and strictly increasing: %d %d after %d", x, y, last)
		}
		last = x
	}
}

// Real evidence: 59 gaps between consecutive run IDs of one workflow, quantiles
// p5/p25/p50/p75/p95 = 1.10M/1.27M/1.54M/1.75M/2.25M (2026-12-30..31).
func TestGatewayRunIDGapsMatchFittedQuantiles(t *testing.T) {
	var sequence gatewayRunSequence
	gaps := make([]float64, 20000)
	previous := int64(gatewayRunIDBase)
	for i := range gaps {
		id := sequence.next()
		gaps[i], previous = float64(id-previous), id
	}
	slices.Sort(gaps)
	quantile := func(p float64) float64 { return gaps[int(p*float64(len(gaps)-1))] }
	for _, check := range []struct{ p, real float64 }{{0.50, 1_542_241}, {0.95, 2_251_369}} {
		if got := quantile(check.p); math.Abs(got-check.real)/check.real > 0.15 {
			t.Fatalf("p%.0f gap=%.0f real=%.0f outside 15%%", check.p*100, got, check.real)
		}
	}
	for _, check := range []struct{ p, fitted float64 }{{0.05, 918_827}, {0.25, 1_228_805}, {0.75, 1_839_711}} {
		if got := quantile(check.p); math.Abs(got-check.fitted)/check.fitted > 0.03 {
			t.Fatalf("p%.0f gap=%.0f fitted=%.0f", check.p*100, got, check.fitted)
		}
	}
}
