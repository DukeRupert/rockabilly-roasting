package api

import (
	"net/http"
	"time"
)

// Param is one input a route takes.
type Param struct {
	Name string `json:"name"`
	In   string `json:"in"`   // "path", "query" or "body"
	Type string `json:"type"` // a JSON Schema type: "string", "integer", "boolean" or "array"
	// Items is an array's element type, "string": arrays are body
	// parameters only.
	Items    string   `json:"items,omitempty"`
	Required bool     `json:"required,omitempty"`
	Enum     []string `json:"enum,omitempty"`
	Help     string   `json:"help,omitempty"`
}

// Route is one endpoint. web registers its routes from Routes and GET
// /api/v1/describe serves it, so a client learns the routes and their inputs
// from the server it is talking to.
type Route struct {
	// Name is the route's name in describe and in errors: "orders.list".
	Name    string
	Method  string
	Path    string // "/api/v1/orders/{id}"
	Summary string
	// Perm is a permission string from platform/auth, which the request's
	// role and token scopes must both hold. Empty only for whoami and
	// describe. A plain string so this package stays a leaf; web's tests
	// check each is one some role holds.
	Perm string
	// Module is a module key whose route this is, or "": with it off the
	// route answers 404.
	Module string
	Params []Param
	Write  bool // anything but a GET
	DryRun bool // takes ?dry_run=1
}

// Pattern is the route's ServeMux pattern.
func (r Route) Pattern() string { return r.Method + " " + r.Path }

// InputSchema renders Params as a JSON Schema object, which is what an MCP
// tool definition takes.
func (r Route) InputSchema() map[string]any {
	props := map[string]any{}
	var required []string
	for _, p := range r.Params {
		prop := map[string]any{"type": p.Type}
		if len(p.Enum) > 0 {
			prop["enum"] = p.Enum
		}
		if p.Items != "" {
			prop["items"] = map[string]any{"type": p.Items}
		}
		if p.Help != "" {
			prop["description"] = p.Help
		}
		props[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// Routes is the API: who and what first, then each resource's routes.
var Routes = concat(
	baseRoutes,
	orderRoutes,
	orderWriteRoutes,
	fulfillmentRoutes,
	productRoutes,
	auditRoutes,
	jobRoutes,
)

func concat(lists ...[]Route) []Route {
	var out []Route
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

var baseRoutes = []Route{
	{
		Name:    "whoami",
		Method:  http.MethodGet,
		Path:    "/api/v1/whoami",
		Summary: "Who the token acts as, and what it may do.",
	},
	{
		Name:    "describe",
		Method:  http.MethodGet,
		Path:    "/api/v1/describe",
		Summary: "Every route the API has, with the inputs each takes.",
	},
}

// Whoami is GET /api/v1/whoami.
type Whoami struct {
	Staff WhoamiStaff `json:"staff"`
	Token WhoamiToken `json:"token"`
	// Permissions are what the token may do: its owner's role's
	// permissions that are also its scopes.
	Permissions []string `json:"permissions"`
}

// WhoamiStaff is the member a token acts as.
type WhoamiStaff struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// WhoamiToken is the token a request was made with. Never its secret.
type WhoamiToken struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Scopes    []string  `json:"scopes"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Description is GET /api/v1/describe.
type Description struct {
	Routes []DescribedRoute `json:"routes"`
}

// DescribedRoute is one route as describe serves it.
type DescribedRoute struct {
	Name        string         `json:"name"`
	Method      string         `json:"method"`
	Path        string         `json:"path"`
	Summary     string         `json:"summary"`
	Permission  string         `json:"permission,omitempty"`
	Module      string         `json:"module,omitempty"`
	Write       bool           `json:"write"`
	DryRun      bool           `json:"dry_run"`
	Params      []Param        `json:"params"`
	InputSchema map[string]any `json:"input_schema"`
}

// Describe is the description of routes.
func Describe(routes []Route) Description {
	out := Description{Routes: make([]DescribedRoute, 0, len(routes))}
	for _, r := range routes {
		params := r.Params
		if params == nil {
			params = []Param{}
		}
		out.Routes = append(out.Routes, DescribedRoute{
			Name: r.Name, Method: r.Method, Path: r.Path, Summary: r.Summary,
			Permission: r.Perm, Module: r.Module, Write: r.Write, DryRun: r.DryRun,
			Params: params, InputSchema: r.InputSchema(),
		})
	}
	return out
}
