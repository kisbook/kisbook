package webroutes

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"kisbook/internal/orm"
)

func TestF1FieldsGetLabelsAndHelp(t *testing.T) {
	mod := orm.Addon("f1w", nil,
		orm.Define("f1w.thing").Fields(
			orm.Str("name").String("Thing Name").Help("Human-readable name"),
			orm.PickL("state", orm.Opt("open", "Open"), orm.Opt("on_hold", "On Hold")),
		),
	)
	reg, err := orm.LoadRegistry(map[string]*orm.Module{"f1w": mod}, []string{"f1w"})
	if err != nil {
		t.Fatal(err)
	}
	def := fieldsGet(reg, "f1w.thing")
	nameDef := def["name"].(map[string]any)
	if nameDef["string"] != "Thing Name" {
		t.Fatalf("name string = %v, want 'Thing Name'", nameDef["string"])
	}
	if nameDef["help"] != "Human-readable name" {
		t.Fatalf("name help = %v, want 'Human-readable name'", nameDef["help"])
	}
	stateDef := def["state"].(map[string]any)
	want := []any{[]any{"open", "Open"}, []any{"on_hold", "On Hold"}}
	if !reflect.DeepEqual(stateDef["selection"], want) {
		t.Fatalf("state selection = %v, want %v", stateDef["selection"], want)
	}
}

func TestRootRedirectsToLoginAndUnknownPaths404(t *testing.T) {
	_, mux, cookie, _ := seedAndLogin(t)

	// Unauthenticated GET / -> 303 to login (like /web).
	rec := doReq(mux, "GET", "/", nil, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET / unauthenticated = %d, want 303", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/web/login") {
		t.Fatalf("GET / redirect Location = %q, want /web/login...", loc)
	}
	// Authenticated GET / -> app shell (200, session_info embedded).
	rec = doReq(mux, "GET", "/", nil, []*http.Cookie{cookie})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / authenticated = %d, want 200", rec.Code)
	}
	// Unknown paths still 404 (catch-all guard), authed or not.
	rec = doReq(mux, "GET", "/nonexistent-xyz", nil, []*http.Cookie{cookie})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /nonexistent-xyz = %d, want 404", rec.Code)
	}
}

func TestF1ApplyContextActiveTest(t *testing.T) {
	env := orm.NewEnvironment(nil)
	applyContext(env, nil)
	if env.IncludeArchived {
		t.Fatal("nil context must not include archived")
	}
	applyContext(env, map[string]any{"active_test": true})
	if env.IncludeArchived {
		t.Fatal("active_test=true must not include archived")
	}
	applyContext(env, map[string]any{"active_test": false})
	if !env.IncludeArchived {
		t.Fatal("active_test=false must include archived")
	}
}
