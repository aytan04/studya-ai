package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/docs"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
)

// operation is what these tests read of one operation of the docs.
type operation struct {
	Security   []map[string][]string `json:"security"`
	Parameters []struct {
		Name string `json:"name"`
		In   string `json:"in"`
	} `json:"parameters"`
}

// swaggerDoc is what these tests read of the docs.
type swaggerDoc struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Paths map[string]map[string]operation `json:"paths"`
}

// generatedDoc is the docs that make swagger generated (internal/docs), as
// the server serves them.
func generatedDoc(t *testing.T) swaggerDoc {
	t.Helper()
	var doc swaggerDoc
	if err := json.Unmarshal([]byte(docs.SwaggerInfo.ReadDoc()), &doc); err != nil {
		t.Fatalf("the docs are not JSON: %v", err)
	}
	return doc
}

// ginParam is a path parameter of gin: :id, or *any.
var ginParam = regexp.MustCompile(`[:*]([A-Za-z0-9_]+)`)

// openAPIPath writes a gin path as the docs do: /quizzes/:id is
// /quizzes/{id}.
func openAPIPath(ginPath string) string {
	return ginParam.ReplaceAllString(ginPath, "{$1}")
}

// notDocumented are the routes that the docs leave out on purpose: Swagger
// itself, and the WebSocket, which the README describes (a WebSocket is no
// HTTP operation that Swagger 2.0 can show).
var notDocumented = map[string]bool{
	"GET /swagger/*any": true,
	"GET /chat":         true,
}

// internal/docs/swagger.json, which make swagger writes beside docs.go, is
// valid JSON, and the same docs as those that the server serves (docs.go):
// the same paths, models and security definitions. So what the tests below
// check of the served docs holds for the file too: every route is in it,
// and every protected one asks for BearerAuth. BearerAuth is the header
// Authorization, which takes "Bearer <access token>".
func TestSwaggerJSONFile(t *testing.T) {
	b, err := os.ReadFile("../docs/swagger.json")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b) {
		t.Fatal("internal/docs/swagger.json is not valid JSON")
	}
	type parts struct {
		Paths               map[string]any `json:"paths"`
		Definitions         map[string]any `json:"definitions"`
		SecurityDefinitions map[string]struct {
			Type        string `json:"type"`
			In          string `json:"in"`
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"securityDefinitions"`
	}
	var file, served parts
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(docs.SwaggerInfo.ReadDoc()), &served); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(file.Paths, served.Paths) || !reflect.DeepEqual(file.Definitions, served.Definitions) ||
		!reflect.DeepEqual(file.SecurityDefinitions, served.SecurityDefinitions) {
		t.Error("swagger.json and docs.go differ: run make swagger, and commit both")
	}
	bearer, ok := file.SecurityDefinitions["BearerAuth"]
	if !ok || bearer.Type != "apiKey" || bearer.In != "header" || bearer.Name != "Authorization" ||
		bearer.Description != "Type: Bearer <access token>" {
		t.Errorf("BearerAuth = %+v (defined: %v), want the apiKey Authorization in the header", bearer, ok)
	}
	operations := 0
	for _, item := range file.Paths {
		ops, _ := item.(map[string]any)
		operations += len(ops)
	}
	if operations < 60 || len(file.Definitions) < 30 {
		t.Errorf("%d operations, %d models: is the file complete?", operations, len(file.Definitions))
	}
}

// The safety net, as the isolation matrix is for workspaces: every route of
// the router is in the docs that make swagger generated, with each of its
// path parameters, and the docs have no operation that is not a route. A
// route added without its swag comment, or a comment left after its route
// went, fails here: run make swagger (and commit internal/docs) after
// changing a handler's comment.
func TestTheDocsListEveryRoute(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	doc := generatedDoc(t)

	documented := map[string]bool{}
	for path, ops := range doc.Paths {
		for method := range ops {
			documented[strings.ToUpper(method)+" "+path] = true
		}
	}
	routes := map[string]bool{}
	for _, r := range srv.Router.Routes() {
		name := r.Method + " " + r.Path
		if notDocumented[name] {
			continue
		}
		path := openAPIPath(r.Path)
		routes[r.Method+" "+path] = true
		op, ok := doc.Paths[path][strings.ToLower(r.Method)]
		if !ok {
			t.Errorf("%s is not in the docs: give its handler a swag comment, then run make swagger", name)
			continue
		}
		for _, m := range ginParam.FindAllStringSubmatch(r.Path, -1) {
			found := false
			for _, p := range op.Parameters {
				found = found || (p.In == "path" && p.Name == m[1])
			}
			if !found {
				t.Errorf("%s: the docs do not name its path parameter %s (@Param %s path …)", name, m[1], m[1])
			}
		}
	}
	for name := range documented {
		if !routes[name] {
			t.Errorf("the docs have %s, which is not a route: fix its @Router, or run make swagger", name)
		}
	}
	for name := range notDocumented {
		method, path, _ := strings.Cut(name, " ")
		if _, ok := doc.Paths[openAPIPath(path)][strings.ToLower(method)]; ok {
			t.Errorf("the docs have %s, which they leave out on purpose", name)
		}
	}
	if len(routes) < 60 {
		t.Errorf("only %d routes: is the router complete?", len(routes))
	}
}

// The docs ask for the access token (@Security BearerAuth) exactly on the
// routes that refuse a request without one: each documented operation is
// sent without a token, and RequireAuth's own 401 means that it needs one.
// (POST /auth/refresh answers 401 too, without a refresh token: it is
// public all the same.)
func TestTheDocsSayWhichRoutesNeedAToken(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	doc := generatedDoc(t)
	docParam := regexp.MustCompile(`\{[^/]+\}`)

	for path, ops := range doc.Paths {
		for method, op := range ops {
			name := strings.ToUpper(method) + " " + path
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(strings.ToUpper(method), docParam.ReplaceAllString(path, "1"), strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			srv.ServeHTTP(rec, req)
			needsToken := rec.Code == http.StatusUnauthorized && strings.Contains(rec.Body.String(), `"message":"Missing or invalid Authorization header"`)
			asksForToken := len(op.Security) == 1 && op.Security[0]["BearerAuth"] != nil
			if needsToken != asksForToken {
				t.Errorf("%s: needs a token: %v (%d without one), but @Security BearerAuth in its docs: %v", name, needsToken, rec.Code, asksForToken)
			}
		}
	}
}

// With SWAGGER_ENABLED, the router serves Swagger UI and the docs, with the
// build's version in their info. Swagger UI is a page with scripts: no CSP
// blocks it. Without SWAGGER_ENABLED, neither is there.
func TestSwaggerUI(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/swagger/index.html", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "swagger-ui") {
		t.Fatalf("GET /swagger/index.html: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp != "" {
		t.Errorf("Swagger UI gets the CSP %q, which blocks its scripts", csp)
	}

	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/swagger/doc.json", nil))
	var served swaggerDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &served); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET /swagger/doc.json: %d, %v", rec.Code, err)
	}
	if served.Info.Version != servertest.Version || len(served.Paths) != len(generatedDoc(t).Paths) {
		t.Errorf("the served docs: version %q, %d paths; want %q and the generated docs", served.Info.Version, len(served.Paths), servertest.Version)
	}

	off := servertest.New(t, servertest.Options{NoDatabase: true, Change: func(d *server.Deps) {
		d.Config.SwaggerEnabled = false
	}})
	for _, path := range []string{"/swagger/index.html", "/swagger/doc.json"} {
		rec := httptest.NewRecorder()
		off.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"message":"Route not found"`) {
			t.Errorf("SWAGGER_ENABLED off, GET %s: %d %s, want 404 Route not found", path, rec.Code, rec.Body)
		}
	}
}

// GET /health says which version runs, and in which APP_ENV: those, and
// "ok", and nothing more (no setting, no host).
func TestHealthShowsTheVersion(t *testing.T) {
	srv := servertest.New(t, servertest.Options{NoDatabase: true})
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))

	var body struct {
		Success bool              `json:"success"`
		Data    map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || !body.Success {
		t.Fatalf("GET /health: %d %s", rec.Code, rec.Body)
	}
	want := map[string]string{"status": "ok", "version": servertest.Version, "env": "test"}
	if len(body.Data) != len(want) {
		t.Errorf("data = %v, want %v", body.Data, want)
	}
	for k, v := range want {
		if body.Data[k] != v {
			t.Errorf("data.%s = %q, want %q", k, body.Data[k], v)
		}
	}
}
