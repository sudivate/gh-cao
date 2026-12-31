package simulator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	gatewayMaxLabelItems     = 64
	gatewayMaxLabelsPerItem  = 100
	gatewayMaxLabelNameBytes = 50
)

// SeedLabels replaces the labels applied to one issue, pull request or
// discussion number of the synthetic repository. GitHub allows at most 100
// labels per item and 50-character label names; the fixture retains at most 64
// labelled items so a simulation stays bounded.
func (a *GatewayAPI) SeedLabels(number int64, names ...string) error {
	if number <= 0 || len(names) > gatewayMaxLabelsPerItem {
		return errors.New("invalid simulator label seed")
	}
	seen := make(map[string]bool, len(names))
	stored := make([]string, 0, len(names))
	for _, name := range names {
		folded := strings.ToLower(name)
		if name == "" || len(name) > gatewayMaxLabelNameBytes || seen[folded] {
			return errors.New("invalid simulator label name")
		}
		seen[folded] = true
		stored = append(stored, name)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.labels[number]; !exists && len(a.labels) >= gatewayMaxLabelItems {
		return errors.New("simulator label fixture capacity exceeded")
	}
	a.labels[number] = stored
	return nil
}

// Labels reports the labels currently applied to one item, in application order.
func (a *GatewayAPI) Labels(number int64) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string{}, a.labels[number]...)
}

// gatewayLabelObject is the REST label shape. Identity and colour derive from
// the name, so a label keeps one identity across requests and runs.
func gatewayLabelObject(name string) map[string]any {
	sum := sha256.Sum256([]byte(strings.ToLower(name)))
	id := int64(sum[0])<<24 | int64(sum[1])<<16 | int64(sum[2])<<8 | int64(sum[3])
	return map[string]any{
		"id": 1_000_000_000 + id, "node_id": "LA_" + hex.EncodeToString(sum[4:12]),
		"url":  "https://api.github.com" + gatewayRepositoryPath + "/labels/" + url.PathEscape(name),
		"name": name, "color": hex.EncodeToString(sum[12:15]), "default": false, "description": nil,
	}
}

func gatewayLabelObjects(names []string) []map[string]any {
	objects := make([]map[string]any, 0, len(names))
	for _, name := range names {
		objects = append(objects, gatewayLabelObject(name))
	}
	return objects
}

// issueLabels serves GET /issues/{n}/labels and
// DELETE /issues/{n}/labels/{name}. Pull requests and discussions share the
// issue number space in the fixture. Removal needs issue or pull-request write
// access, which only the receiving installation holds. The mutex is held.
func (a *GatewayAPI) issueLabels(w http.ResponseWriter, r *http.Request, token, tail string) {
	rawNumber, rest, found := strings.Cut(tail, "/")
	number, err := strconv.ParseInt(rawNumber, 10, 64)
	if !found || err != nil || number <= 0 || rest != "labels" && !strings.HasPrefix(rest, "labels/") {
		writeNotFound(w)
		return
	}
	applied, exists := a.labels[number]
	name, hasName := strings.CutPrefix(rest, "labels/")
	switch {
	case r.Method == http.MethodGet && !hasName:
		if !exists {
			writeNotFound(w)
			return
		}
		a.stats.LabelReads++
		_ = json.NewEncoder(w).Encode(gatewayLabelObjects(applied))
	case r.Method == http.MethodDelete && hasName && name != "":
		if token != gatewayReceivingToken {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by integration"})
			return
		}
		if !exists {
			writeNotFound(w)
			return
		}
		position := -1
		for index, label := range applied {
			if strings.EqualFold(label, name) {
				position = index
				break
			}
		}
		if position < 0 {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Label does not exist"})
			return
		}
		remaining := append(append([]string{}, applied[:position]...), applied[position+1:]...)
		a.labels[number] = remaining
		a.stats.LabelRemovals++
		_ = json.NewEncoder(w).Encode(gatewayLabelObjects(remaining))
	default:
		w.Header().Set("Allow", "GET, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Method Not Allowed"})
	}
}
