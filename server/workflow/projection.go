package workflow

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	projectionResultProjected = "projected"
	projectionResultFull      = "full"
)

// compactListFields are the workflow fields a list served from the store's compact projection
// provides. They come from scalar columns and the label table, so such a page neither decodes the
// stored workflow JSON nor hydrates node status.
var compactListFields = []string{
	"metadata.name",
	"metadata.namespace",
	"metadata.uid",
	"metadata.resourceVersion",
	"metadata.creationTimestamp",
	"metadata.labels",
	"status.phase",
	"status.startedAt",
	"status.finishedAt",
}

// listProjectionPages counts the list requests whose field mask the compact projection supports, by
// whether the page was actually projected or read in full because it reaches the archive. It makes
// the dispatch measurable without changing the page itself.
var listProjectionPages = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "argo_fork_workflow_list_projection_total",
	Help: "Workflow list pages requested with a compact-projection field mask, by result.",
}, []string{"result"})

// compactListFieldsSupported reports whether every workflow field the request's mask selects is one
// the compact projection provides. A mask that excludes fields, or that is absent, selects fields
// such as the spec and node status that only the stored workflow JSON holds.
func compactListFieldsSupported(mask string) bool {
	if mask == "" || strings.HasPrefix(mask, "-") {
		return false
	}
	for spec := range strings.SplitSeq(mask, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		// A list-level field selects part of the list metadata, which a projected page carries whole.
		if spec == "items" {
			return false
		}
		item, ok := strings.CutPrefix(spec, "items.")
		if !ok {
			continue
		}
		if !compactListItemFieldSupported(item) {
			return false
		}
	}
	return true
}

// compactListItemFieldSupported reports whether one item field, relative to the workflow, is
// selected from the projection. A field at or below a projected field is kept by the cleaner
// exactly as it would be from a whole workflow; a field at or above one would also select stored
// fields the projection does not hold.
func compactListItemFieldSupported(field string) bool {
	for _, provided := range compactListFields {
		if field == provided || strings.HasPrefix(field, provided+".") {
			return true
		}
	}
	return false
}
