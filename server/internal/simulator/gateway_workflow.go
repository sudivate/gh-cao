package simulator

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
)

const (
	gatewayWorkflowDispatchTrigger = "workflow_dispatch"
	// The 2026-03-10 REST version returns run details instead of an empty 204.
	gatewayRunDetailsVersion = "2026-03-10"
	gatewayRunIDBase         = 40_000_000_000
	gatewayMaxInputs         = 25
)

// Gap between the IDs of consecutive workflow runs created by one active
// workflow: log-normal, n=59 gaps from 60 mined runs of one repository over a
// ~11 h window ending 2026-12-31 (KS 0.11 < 0.177 at 5%; quantiles p5/p50/p95
// 1.10M/1.54M/2.25M real vs 0.92M/1.50M/2.46M fitted). Run IDs are a global
// platform counter, so a repository sees a thinned, strictly increasing sequence.
const (
	gatewayRunGapMu    = 14.223
	gatewayRunGapSigma = 0.299
)

// gatewayRunSequence mints strictly increasing synthetic workflow run IDs. Each
// gap is drawn from its own PCG stream keyed by the dispatch ordinal, so the
// sequence is reproducible and independent of every other simulator stream.
type gatewayRunSequence struct {
	ordinal uint64
	last    int64
}

func (s *gatewayRunSequence) next() int64 {
	s.ordinal++
	rng := rand.New(rand.NewPCG(0x9a7e3a11d15a7c4, s.ordinal)) // #nosec G115,G404 -- reproducible simulation, not security.
	gap := int64(math.Round(math.Exp(gatewayRunGapMu + gatewayRunGapSigma*rng.NormFloat64())))
	if s.last == 0 {
		s.last = gatewayRunIDBase
	}
	s.last += max(gap, 1)
	return s.last
}

// gatewayAppPermissions is shared by installation tokens and the App identity so
// both report the same role separation: receiving reads, dispatch writes.
func gatewayAppPermissions(appID int) map[string]string {
	permissions := map[string]string{"metadata": "read", "contents": "read", "actions": "read", "vulnerability_alerts": "read"}
	if appID == 2 {
		permissions["contents"], permissions["actions"] = "write", "write"
	}
	return permissions
}

func gatewayError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"message": message, "documentation_url": "https://docs.github.com/rest", "status": strconv.Itoa(status),
	})
}

// gatewayJWTIssuer reads the unverified issuer claim of an App JWT. Signatures
// are intentionally not checked; this only selects the synthetic App.
func gatewayJWTIssuer(authorization string) (int, bool) {
	token, found := strings.CutPrefix(authorization, "Bearer ")
	parts := strings.Split(token, ".")
	if !found || len(parts) != 3 {
		return 0, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0, false
	}
	var claims struct {
		Issuer json.Number `json:"iss"`
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	if decoder.Decode(&claims) != nil {
		return 0, false
	}
	id, err := strconv.Atoi(claims.Issuer.String())
	return id, err == nil && (id == 1 || id == 2)
}

// app serves GET /app for the authenticated GitHub App.
func (a *GatewayAPI) app(w http.ResponseWriter, r *http.Request) {
	id, ok := gatewayJWTIssuer(r.Header.Get("Authorization"))
	if !ok {
		gatewayError(w, http.StatusUnauthorized, "A JSON web token could not be decoded")
		return
	}
	if r.Method != http.MethodGet {
		writeNotFound(w)
		return
	}
	events := []string{}
	if id == 1 {
		events = []string{"issues", "issue_comment", "pull_request", "dependabot_alert"}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": id, "slug": "simulator-gateway-" + strconv.Itoa(id), "name": "Simulator gateway " + strconv.Itoa(id),
		"owner":       map[string]any{"id": GatewayOwnerID, "login": "simulator", "type": "Organization"},
		"permissions": gatewayAppPermissions(id), "events": events,
	})
}

// workflowDispatch serves POST actions/workflows/{file}/dispatches for the
// dispatch role. Numeric workflow IDs are not modeled and return 404.
func (a *GatewayAPI) workflowDispatch(w http.ResponseWriter, r *http.Request, workflow string) {
	name := gatewayWorkflowPrefix + workflow
	source, exists := a.revisions[a.head][name]
	if !exists || strings.Contains(workflow, "/") {
		writeNotFound(w)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 65536))
	if err != nil || len(data) >= 65536 {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	var request struct {
		Ref              *string                    `json:"ref"`
		Inputs           map[string]json.RawMessage `json:"inputs"`
		ReturnRunDetails bool                       `json:"return_run_details"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || request.Ref == nil {
		gatewayError(w, http.StatusUnprocessableEntity, "Invalid request.\n\nFor 'properties/ref', nil is not a string.")
		return
	}
	if *request.Ref != "main" && *request.Ref != "refs/heads/main" {
		gatewayError(w, http.StatusUnprocessableEntity, "No ref found for: "+*request.Ref)
		return
	}
	if len(request.Inputs) > gatewayMaxInputs {
		gatewayError(w, http.StatusUnprocessableEntity, "Invalid Request. Only 25 properties are allowed.")
		return
	}
	for _, value := range request.Inputs {
		if bytes.HasPrefix(value, []byte("{")) || bytes.HasPrefix(value, []byte("[")) || bytes.Equal(value, []byte("null")) {
			gatewayError(w, http.StatusUnprocessableEntity, "Invalid Request. Inputs must be strings, numbers or booleans.")
			return
		}
	}
	if !bytes.Contains(source, []byte(gatewayWorkflowDispatchTrigger)) {
		gatewayError(w, http.StatusUnprocessableEntity, "Workflow does not have 'workflow_dispatch' trigger")
		return
	}
	if len(a.dispatches) >= 128 {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	version := r.Header.Get("X-GitHub-Api-Version")
	runID := a.runs.next()
	a.dispatches = append(a.dispatches, GatewayDispatch{
		EventType: gatewayWorkflowDispatchTrigger, Payload: data, APIVersion: version,
		Workflow: workflow, Ref: *request.Ref, RunID: runID,
	})
	if version < gatewayRunDetailsVersion && !request.ReturnRunDetails {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	id := strconv.FormatInt(runID, 10)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"workflow_run_id": runID,
		"run_url":         "https://api.github.com" + gatewayRepositoryPath + "/actions/runs/" + id,
		"html_url":        "https://github.com/" + GatewayRepositoryName + "/actions/runs/" + id,
	})
}
