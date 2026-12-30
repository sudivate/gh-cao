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
)

const (
	gatewayMaxLabelItems    = 64
	gatewayMaxLabelsPerItem = 100
	gatewayMaxLabelName     = 50
	gatewayMaxLabelRemovals = 128
)

// GatewayLabelRemoval records one accepted label removal without credentials.
type GatewayLabelRemoval struct {
	Number     int64
	Label      string
	APIVersion string
}

type gatewayLabelState struct {
	items    map[int64][]string
	removals []GatewayLabelRemoval
}

// SeedLabels replaces the labels applied to one issue, pull request or other
// numbered item. Labels are unique case-insensitively, as on GitHub. The fixture
// retains at most 64 items of at most 100 labels each.
func (a *GatewayAPI) SeedLabels(number int64, labels ...string) error {
	if number <= 0 || len(labels) > gatewayMaxLabelsPerItem {
		return errors.New("invalid simulator label item")
	}
	seen := make(map[string]struct{}, len(labels))
	for _, label := range labels {
		key := strings.ToLower(label)
		if _, duplicate := seen[key]; duplicate || label == "" || len(label) > gatewayMaxLabelName ||
			strings.TrimSpace(label) != label {
			return errors.New("invalid simulator label")
		}
		seen[key] = struct{}{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, exists := a.labels.items[number]; !exists && len(a.labels.items) >= gatewayMaxLabelItems {
		return errors.New("simulator label fixtures exceed capacity")
	}
	if a.labels.items == nil {
		a.labels.items = make(map[int64][]string)
	}
	a.labels.items[number] = slices.Clone(labels)
	return nil
}

// LabelRemovals returns accepted removals in request order.
func (a *GatewayAPI) LabelRemovals() []GatewayLabelRemoval {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.labels.removals)
}

// removeLabel serves DELETE /repos/{owner}/{repo}/issues/{number}/labels/{name}.
// Only the receiving installation holds issue write access; the repository-only
// dispatch installation is refused as GitHub refuses a token without the
// permission. Success returns the labels that remain on the item.
func (a *GatewayAPI) removeLabel(w http.ResponseWriter, r *http.Request, token, rest string) {
	if token != gatewayReceivingToken {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Resource not accessible by integration"})
		return
	}
	numberText, labelPath, ok := strings.Cut(rest, "/labels/")
	number, err := strconv.ParseInt(numberText, 10, 64)
	name, nameErr := url.PathUnescape(labelPath)
	if !ok || err != nil || number <= 0 || nameErr != nil || name == "" {
		writeNotFound(w)
		return
	}
	applied, exists := a.labels.items[number]
	if !exists {
		writeNotFound(w)
		return
	}
	index := slices.IndexFunc(applied, func(label string) bool { return strings.EqualFold(label, name) })
	if index < 0 {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Label does not exist", "status": "404"})
		return
	}
	if len(a.labels.removals) >= gatewayMaxLabelRemovals {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	a.labels.removals = append(a.labels.removals, GatewayLabelRemoval{
		Number: number, Label: applied[index], APIVersion: r.Header.Get("X-GitHub-Api-Version"),
	})
	remaining := slices.Delete(slices.Clone(applied), index, index+1)
	a.labels.items[number] = remaining
	listing := make([]map[string]any, 0, len(remaining))
	for _, label := range remaining {
		listing = append(listing, gatewayLabelObject(label))
	}
	_ = json.NewEncoder(w).Encode(listing)
}

func gatewayLabelObject(name string) map[string]any {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(strings.ToLower(name)))
	sum := hash.Sum32()
	return map[string]any{
		"id": 208045946 + int64(sum%1_000_000), "node_id": "LA_simulator" + strconv.FormatUint(uint64(sum), 36),
		"url":         "https://api.github.com" + gatewayRepositoryPath + "/labels/" + url.PathEscape(name),
		"name":        name,
		"description": nil,
		"color":       strconv.FormatUint(uint64(sum&0xffffff)|0x1000000, 16)[1:],
		"default":     false,
	}
}
