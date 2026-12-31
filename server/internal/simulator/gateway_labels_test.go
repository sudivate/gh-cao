package simulator

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-github/v66/github"
)

func gatewayLabelFixture(t *testing.T) *GatewayAPI {
	t.Helper()
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.SeedLabels(42, "ready / deploy", "Bug", "triage"); err != nil {
		t.Fatal(err)
	}
	return api
}

func gatewayLabelNames(t *testing.T, body string) []string {
	t.Helper()
	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(body), &labels); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, label := range labels {
		names = append(names, label.Name)
	}
	return names
}

func TestGatewayAPIRemovesIssueLabels(t *testing.T) {
	api := gatewayLabelFixture(t)
	receiving, dispatch := "token "+gatewayReceivingToken, "token "+gatewayDispatchToken
	base := gatewayRepositoryPath + "/issues/42/labels"
	for _, test := range []struct {
		name, method, endpoint, token string
		status                        int
		labels                        []string
	}{
		{"unauthenticated", "DELETE", base + "/triage", "", 401, nil},
		{"dispatch_role_cannot_write", "DELETE", base + "/triage", dispatch, 403, nil},
		{"unknown_item", "DELETE", gatewayRepositoryPath + "/issues/7/labels/triage", receiving, 404, nil},
		{"unapplied_label", "DELETE", base + "/missing", receiving, 404, nil},
		{"unsupported_method", "POST", base, receiving, 405, nil},
		{"read_before", "GET", base, receiving, 200, []string{"ready / deploy", "Bug", "triage"}},
		{"escaped_name_case_insensitive", "DELETE", "/api/v3" + base + "/" + url.PathEscape("READY / deploy"), receiving, 200, []string{"Bug", "triage"}},
		{"repeat_removal_is_missing", "DELETE", base + "/" + url.PathEscape("ready / deploy"), receiving, 404, nil},
		{"remaining_labels", "DELETE", base + "/bug", receiving, 200, []string{"triage"}},
		{"read_after", "GET", base, receiving, 200, []string{"triage"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), test.method, test.endpoint, nil)
			request.Header.Set("Authorization", test.token)
			response := httptest.NewRecorder()
			api.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.status, response.Body)
			}
			if test.labels != nil && !slices.Equal(gatewayLabelNames(t, response.Body.String()), test.labels) {
				t.Fatalf("labels=%s want=%v", response.Body, test.labels)
			}
		})
	}
	if got := api.Labels(42); !slices.Equal(got, []string{"triage"}) {
		t.Fatalf("applied labels=%v", got)
	}
	if stats := api.Stats(); stats.LabelRemovals != 2 || stats.LabelReads != 2 {
		t.Fatalf("stats=%+v", stats)
	}
}

func TestGatewayAPILabelObjectsAreStableGitHubShapedValues(t *testing.T) {
	first, second := gatewayLabelObject("Bug"), gatewayLabelObject("bug")
	if first["id"] != second["id"] || first["node_id"] != second["node_id"] || first["color"] != second["color"] {
		t.Fatal("label identity depends on name case")
	}
	if gatewayLabelObject("triage")["id"] == first["id"] {
		t.Fatal("distinct labels share an identity")
	}
	color, _ := first["color"].(string)
	id, _ := first["id"].(int64)
	if len(color) != 6 || id < 1_000_000_000 || !strings.HasPrefix(first["node_id"].(string), "LA_") ||
		first["default"] != false || first["description"] != nil ||
		first["url"] != "https://api.github.com"+gatewayRepositoryPath+"/labels/Bug" {
		t.Fatalf("label object=%v", first)
	}
}

func TestGatewayAPILabelSeedsAreBounded(t *testing.T) {
	api, err := NewGatewayAPI(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, names := range [][]string{{""}, {strings.Repeat("x", 51)}, {"a", "A"}, make([]string, 101)} {
		if api.SeedLabels(1, names...) == nil {
			t.Fatalf("invalid labels %d accepted", len(names))
		}
	}
	if api.SeedLabels(0, "a") == nil {
		t.Fatal("non-positive item accepted")
	}
	for number := int64(1); number <= gatewayMaxLabelItems; number++ {
		if err := api.SeedLabels(number, "label-"+strconv.FormatInt(number, 10)); err != nil {
			t.Fatal(err)
		}
	}
	if api.SeedLabels(gatewayMaxLabelItems+1, "a") == nil {
		t.Fatal("label item capacity exceeded")
	}
	if err := api.SeedLabels(1, "replaced"); err != nil || !slices.Equal(api.Labels(1), []string{"replaced"}) {
		t.Fatal("existing item could not be reseeded at capacity")
	}
}

func TestGatewayAPIServesTheGoGitHubLabelRemovalWireFormat(t *testing.T) {
	api := gatewayLabelFixture(t)
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	client := github.NewClient(&http.Client{Transport: gatewayTokenTransport(gatewayReceivingToken)})
	base, err := url.Parse(server.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	client.BaseURL = base
	owner, repository, _ := strings.Cut(GatewayRepositoryName, "/")
	response, err := client.Issues.RemoveLabelForIssue(t.Context(), owner, repository, 42, "ready / deploy")
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("removal failed: %v", err)
	}
	if response, err = client.Issues.RemoveLabelForIssue(t.Context(), owner, repository, 42, "ready / deploy"); err == nil ||
		response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatal("removing an absent label did not return 404")
	}
	labels, _, err := client.Issues.ListLabelsByIssue(t.Context(), owner, repository, 42, nil)
	if err != nil || len(labels) != 2 || labels[0].GetName() != "Bug" {
		t.Fatalf("labels=%v err=%v", labels, err)
	}
}

type gatewayTokenTransport string

func (token gatewayTokenTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	copy := request.Clone(request.Context())
	copy.Header.Set("Authorization", "token "+string(token))
	return http.DefaultTransport.RoundTrip(copy)
}

func TestGatewayAPIGrantsLabelWriteToTheReceivingInstallationOnly(t *testing.T) {
	api := gatewayLabelFixture(t)
	for id, write := range map[string]bool{"1": true, "2": false} {
		response := gatewayRequest(t, api, "GET", "/app/installations/"+id, "Bearer synthetic-app-jwt", "")
		var installation struct {
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &installation); err != nil {
			t.Fatal(err)
		}
		if got := installation.Permissions["issues"] == "write" && installation.Permissions["pull_requests"] == "write"; got != write {
			t.Fatalf("installation %s label write=%v want %v", id, got, write)
		}
	}
}
