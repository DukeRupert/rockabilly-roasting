package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/dukerupert/hiri/internal/api"
)

// A route's inputs are checked against its table entry before its handler
// runs: a query parameter it does not take, one given twice, a value outside
// its enum or of the wrong type, or a page out of range, is a 400. Nothing is
// ignored, so a client that sends dry_run to a route without it is told.

// apiError is an answer the API gives in its own words: a bad parameter, a
// path no route has, a method a route does not take. mapError reads it, so it
// goes through Error like every other failure.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

var (
	errAPINotFound         = &apiError{status: http.StatusNotFound, msg: "not found"}
	errAPIMethodNotAllowed = &apiError{status: http.StatusMethodNotAllowed, msg: "method not allowed"}
)

func badParam(format string, a ...any) error {
	return &apiError{status: http.StatusBadRequest, msg: fmt.Sprintf(format, a...)}
}

type apiParamsKey struct{}

// apiInputs are a request's checked query values, its page, the route it
// is, and whether it asked for a dry run.
type apiInputs struct {
	query         map[string]string
	limit, offset int
	route         string
	dryRun        bool
}

// withAPIParams checks r's query against rt and puts the values on the
// context for h.
func withAPIParams(rt api.Route, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in, err := parseAPIQuery(rt, r)
		if err != nil {
			Error(w, r, err)
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), apiParamsKey{}, in)))
	})
}

func parseAPIQuery(rt api.Route, r *http.Request) (apiInputs, error) {
	in := apiInputs{query: map[string]string{}, limit: api.DefaultLimit, route: rt.Name}
	byName := map[string]api.Param{}
	for _, p := range rt.Params {
		if p.In == "query" {
			byName[p.Name] = p
		}
	}
	for name, values := range r.URL.Query() {
		// dry_run, on a route whose entry takes it, and only there.
		if name == "dry_run" && rt.DryRun {
			if len(values) != 1 {
				return in, badParam("dry_run is given more than once")
			}
			switch values[0] {
			case "1", "true":
				in.dryRun = true
			case "0", "false":
			default:
				return in, badParam("dry_run is 1 or 0, not %q", values[0])
			}
			continue
		}
		p, ok := byName[name]
		if !ok {
			return in, badParam("%s takes no parameter %q", rt.Name, name)
		}
		if len(values) != 1 {
			return in, badParam("%s is given more than once", name)
		}
		v := values[0]
		if len(p.Enum) > 0 && !slices.Contains(p.Enum, v) {
			return in, badParam("%s is one of %v, not %q", name, p.Enum, v)
		}
		switch p.Type {
		case "integer":
			if _, err := strconv.Atoi(v); err != nil {
				return in, badParam("%s is a whole number, not %q", name, v)
			}
		case "boolean":
			if _, err := strconv.ParseBool(v); err != nil {
				return in, badParam("%s is true or false, not %q", name, v)
			}
		}
		in.query[name] = v
	}
	if v, ok := in.query["limit"]; ok {
		in.limit, _ = strconv.Atoi(v) //nolint:errcheck // checked above
		if in.limit < 1 || in.limit > api.MaxLimit {
			return in, badParam("limit is 1 to %d, not %d", api.MaxLimit, in.limit)
		}
	}
	if v, ok := in.query["offset"]; ok {
		in.offset, _ = strconv.Atoi(v) //nolint:errcheck // checked above
		if in.offset < 0 {
			return in, badParam("offset is 0 or more, not %d", in.offset)
		}
	}
	return in, nil
}

func apiInputsOf(r *http.Request) apiInputs {
	in, _ := r.Context().Value(apiParamsKey{}).(apiInputs)
	return in
}

// queryString is a query parameter's value, "" when absent.
func queryString(r *http.Request, name string) string { return apiInputsOf(r).query[name] }

// queryUUID is a query parameter that names a row, nil when absent.
func queryUUID(r *http.Request, name string) (*uuid.UUID, error) {
	v := queryString(r, name)
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, badParam("%s is an id, not %q", name, v)
	}
	return &id, nil
}

// queryTime is an RFC 3339 query parameter, nil when absent.
func queryTime(r *http.Request, name string) (*time.Time, error) {
	v := queryString(r, name)
	if v == "" {
		return nil, nil
	}
	ts, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, badParam("%s is an RFC 3339 time, like 2026-11-28T09:00:00Z, not %q", name, v)
	}
	return &ts, nil
}

// apiPathID is the {id} the route names. One that is not an id names
// nothing, so it is not found.
func apiPathID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, errAPINotFound
	}
	return id, nil
}

// apiPage is the request's limit and offset.
func apiPage(r *http.Request) (limit, offset int) {
	in := apiInputsOf(r)
	if in.limit == 0 {
		return api.DefaultLimit, in.offset
	}
	return in.limit, in.offset
}

// utc is t in UTC, as every time the API answers with is.
func utc(t time.Time) time.Time { return t.UTC() }

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func idString(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}
