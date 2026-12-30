package simulator

import (
	"encoding/json"
	"errors"
	"hash/fnv"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	gatewayIssuePath        = gatewayRepositoryPath + "/issues/"
	gatewayMaxLabelItems    = 64
	gatewayMaxItemLabels    = 100
	gatewayMaxLabelRemovals = 128
	gatewayLabelNameLimit   = 50
)

// GatewayLabelRemoval records one accepted label removal. It holds only the
// synthetic item number, label name and requested API version.
type GatewayLabelRemoval struct {
	Number     int64
	Label      string
	APIVersion string
}

// SeedLabels registers an issue or pull request with the labels currently
// applied to it. GitHub serves both through the issues label endpoints, so one
// seed covers issues, pull requests and their removal commands. Re-seeding an
// item replaces its labels. Discussions use GraphQL and are not served here.
func (a *GatewayAPI) SeedLabels(number int64, labels ...string) error {
	if number <= 0 || len(labels) > gatewayMaxItemLabels {
		return errors.New("invalid simulator label item")
	}
	seen := make(map[string]bool, len(labels))
	for _, name := range labels {
		key := strings.ToLower(name)
		if name == "" || utf8.RuneCountInString(name) > gatewayLabelNameLimit || seen[key] {
			return errors.New("invalid simulator label name")
		}
		seen[key] = true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.labels[number]; !exists && len(a.labels) >= gatewayMaxLabelItems {
		return errors.New("simulator label item capacity exceeded")
	}
	if a.labels == nil {
		a.labels = make(map[int64][]string)
	}
	a.labels[number] = slices.Clone(labels)
	return nil
}

// LabelRemovals returns a copy of accepted label removals in request order.
func (a *GatewayAPI) LabelRemovals() []GatewayLabelRemoval {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.removals)
}

// gatewayLabelObject is the GitHub-shaped label with identifiers derived only
// from the label name, so a fixed fixture yields identical payloads.
func gatewayLabelObject(name string) map[string]any {
	digest := fnv.New64a()
	_, _ = digest.Write([]byte(strings.ToLower(name)))
	id := int64(2_000_000_000 + digest.Sum64()%1_000_000_000) // #nosec G115 -- bounded modulo, synthetic identifier.
	return map[string]any{
		"id": id, "node_id": "LA_kwDO" + strconv.FormatInt(id, 36),
		"url":  "https://api.github.com" + gatewayRepositoryPath + "/labels/" + url.PathEscape(name),
		"name": name, "color": strconv.FormatUint(digest.Sum64()&0xffffff|0x1000000, 16)[1:],
		"default": false, "description": nil,
	}
}

// removeLabel serves DELETE /repos/{r}/issues/{n}/labels/{name}. Only the
// receiving installation holds issues write access; the dispatch installation
// is denied like any integration without that permission.
func (a *GatewayAPI) removeLabel(w http.ResponseWriter, r *http.Request, token string) {
	rest := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v3")
	rest = strings.TrimPrefix(rest, gatewayIssuePath)
	numberText, name, ok := strings.Cut(rest, "/labels/")
	number, err := strconv.ParseInt(numberText, 10, 64)
	label, unescapeErr := url.PathUnescape(name)
	if !ok || err != nil || number <= 0 || unescapeErr != nil || label == "" || strings.Contains(name, "/") {
		writeNotFound(w)
		return
	}
	if token != gatewayReceivingToken {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by integration"})
		return
	}
	labels, exists := a.labels[number]
	if !exists {
		writeNotFound(w)
		return
	}
	index := slices.IndexFunc(labels, func(applied string) bool { return strings.EqualFold(applied, label) })
	if index < 0 {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Label does not exist", "status": "404"})
		return
	}
	if len(a.removals) >= gatewayMaxLabelRemovals {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	a.removals = append(a.removals, GatewayLabelRemoval{
		Number: number, Label: labels[index], APIVersion: r.Header.Get("X-GitHub-Api-Version"),
	})
	remaining := slices.Delete(slices.Clone(labels), index, index+1)
	a.labels[number] = remaining
	body := make([]map[string]any, 0, len(remaining))
	for _, applied := range remaining {
		body = append(body, gatewayLabelObject(applied))
	}
	_ = json.NewEncoder(w).Encode(body)
}
