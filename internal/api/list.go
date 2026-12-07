package api

// List is every list answer: a page of items, how many there are in all, and
// the page asked for.
type List[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// Paging limits for list routes.
const (
	DefaultLimit = 50
	MaxLimit     = 200
)

// listParams are the parameters every list route takes.
func listParams(more ...Param) []Param {
	return append(more,
		Param{Name: "limit", In: "query", Type: "integer", Help: "how many to return, 1 to 200 (default 50)"},
		Param{Name: "offset", In: "query", Type: "integer", Help: "how many to skip (default 0)"},
	)
}

func idParam(what string) Param {
	return Param{Name: "id", In: "path", Type: "string", Required: true, Help: "the " + what + "'s id"}
}
