//go:build contract

// Package contract live-compares Kisbook's HTTP/RPC surface against the
// Python Odoo 19 reference (read-only probes on the Python side).
//
// Run (both servers up; Kisbook ideally on a scratch DB):
//
//	go test -tags contract ./tests/contract/ -count=1 -v \
//	  -contract.kisbook=http://127.0.0.1:8072 \
//	  -contract.python=http://127.0.0.1:8069
//
// Unreachable servers skip with a reason (scripts/check.sh treats the
// skip as a warning unless CHECK_STRICT=1).
package contract

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	kisbookURL  = flag.String("contract.kisbook", "http://127.0.0.1:8070", "Kisbook base URL")
	pythonURL   = flag.String("contract.python", "http://127.0.0.1:8069", "Python reference base URL")
	kisbookPass = flag.String("contract.kisbook-pass", "admin", "Kisbook admin password")
	pythonPass  = flag.String("contract.python-pass", "123", "Python admin password")
	strict      = flag.Bool("contract.strict", false, "fail instead of skip when a server is unreachable")
)

type client struct {
	base string
	hc   *http.Client
}

func probe(base string) bool {
	hc := &http.Client{Timeout: 3 * time.Second}
	resp, err := hc.Get(base + "/web/login")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func newClient(t *testing.T, base, user, pass string) *client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &client{base: base, hc: &http.Client{Jar: jar, Timeout: 30 * time.Second}}
	// Login page -> CSRF token -> POST credentials.
	resp, err := c.hc.Get(base + "/web/login")
	if err != nil {
		t.Fatalf("GET login %s: %v", base, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`).FindSubmatch(body)
	if m == nil {
		t.Fatalf("no csrf token on %s/web/login", base)
	}
	form := url.Values{
		"csrf_token": {string(m[1])},
		"login":      {user},
		"password":   {pass},
	}
	resp2, err := c.hc.PostForm(base+"/web/login", form)
	if err != nil {
		t.Fatalf("POST login %s: %v", base, err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if strings.Contains(resp2.Request.URL.Path, "/web/login") || strings.Contains(string(body2), "Wrong login/password") {
		t.Fatalf("login failed for %s as %s (final=%s)", base, user, resp2.Request.URL)
	}
	return c
}

type rpcEnvelope struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func (c *client) rpc(t *testing.T, path string, params any) any {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "call", "params": params,
	})
	resp, err := c.hc.Post(c.base+path, "application/json", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("POST %s%s: %v", c.base, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode %s%s: %v (%s)", c.base, path, err, raw)
	}
	if len(env.Error) > 0 && string(env.Error) != "null" {
		t.Fatalf("%s%s error: %s", c.base, path, env.Error)
	}
	var out any
	if err := json.Unmarshal(env.Result, &out); err != nil {
		t.Fatalf("result %s%s: %v", c.base, path, err)
	}
	return out
}

func (c *client) callKW(t *testing.T, model, method string, args []any, kwargs map[string]any) any {
	t.Helper()
	if args == nil {
		args = []any{}
	}
	if kwargs == nil {
		kwargs = map[string]any{}
	}
	return c.rpc(t, "/web/dataset/call_kw", map[string]any{
		"model": model, "method": method, "args": args, "kwargs": kwargs,
	})
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func TestContractAgainstPythonReference(t *testing.T) {
	gOK, pOK := probe(*kisbookURL), probe(*pythonURL)
	if !gOK || !pOK {
		msg := fmt.Sprintf("contract servers unreachable (kisbook=%v python=%v); start Kisbook on %s and Python reference on %s", gOK, pOK, *kisbookURL, *pythonURL)
		if *strict {
			t.Fatalf("%s", msg)
		}
		t.Skip(msg)
	}
	g := newClient(t, *kisbookURL, "admin", *kisbookPass)
	p := newClient(t, *pythonURL, "admin", *pythonPass)

	// --- session_info core keys on both sides -------------------------
	gInfo := asMap(g.rpc(t, "/web/session/get_session_info", map[string]any{}))
	pInfo := asMap(p.rpc(t, "/web/session/get_session_info", map[string]any{}))
	for _, key := range []string{"uid", "username", "name", "user_companies"} {
		if _, ok := gInfo[key]; !ok {
			t.Errorf("kisbook session_info missing key %q", key)
		}
		if _, ok := pInfo[key]; !ok {
			t.Errorf("python session_info missing key %q (reference shape changed?)", key)
		}
	}

	// --- fields_get res.users: types + required on common fields -----
	gFG := asMap(g.callKW(t, "res.users", "fields_get", []any{[]any{}}, nil))
	pFG := asMap(p.callKW(t, "res.users", "fields_get", []any{[]any{}}, nil))
	for _, fname := range []string{"login", "name", "company_id"} {
		gf, pf := asMap(gFG[fname]), asMap(pFG[fname])
		if gf["type"] != pf["type"] {
			t.Errorf("res.users.%s type: kisbook=%v python=%v", fname, gf["type"], pf["type"])
		}
	}
	if asMap(gFG["login"])["required"] != asMap(pFG["login"])["required"] {
		t.Errorf("res.users.login required differs: kisbook=%v python=%v",
			asMap(gFG["login"])["required"], asMap(pFG["login"])["required"])
	}

	// --- get_views res.users list contains <list> and login field ----
	for name, c := range map[string]*client{"kisbook": g, "python": p} {
		// OWL shape: args = [[ [view_id|null, view_type], ... ]]
		views := asMap(c.callKW(t, "res.users", "get_views", []any{[]any{[]any{nil, "list"}}}, nil))
		arch := fmt.Sprint(asMap(asMap(views["views"])["list"])["arch"])
		if !strings.Contains(arch, "<list") || !strings.Contains(arch, "login") {
			t.Errorf("%s get_views list arch missing <list>/login: %.120s", name, arch)
		}
	}

	// --- load_menus non-trivial on both (GET endpoint, same URL) -------
	for name, c := range map[string]*client{"kisbook": g, "python": p} {
		resp, err := c.hc.Get(c.base + "/web/webclient/load_menus")
		if err != nil {
			t.Errorf("%s load_menus GET: %v", name, err)
			continue
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s load_menus status = %d (%s)", name, resp.StatusCode, raw)
			continue
		}
		if len(raw) < 100 {
			t.Errorf("%s load_menus suspiciously small: %d bytes", name, len(raw))
		}
	}

	// --- search admin on both -----------------------------------------
	for name, c := range map[string]*client{"kisbook": g, "python": p} {
		found := c.callKW(t, "res.users", "search", []any{[]any{[]any{"login", "=", "admin"}}}, nil)
		arr, _ := found.([]any)
		if len(arr) != 1 {
			t.Errorf("%s search admin: got %v, want exactly 1", name, found)
		}
	}

	// --- Kisbook-only CRUD round-trip (scratch/write side) --------------
	login := fmt.Sprintf("contract_%d", time.Now().Unix())
	created := g.callKW(t, "res.users", "create", []any{map[string]any{"login": login, "name": "Contract Probe"}}, nil)
	cid := int(created.(float64))
	read := g.callKW(t, "res.users", "read", []any{[]any{cid}}, map[string]any{"fields": []any{"login", "name"}}).([]any)
	if len(read) != 1 || asMap(read[0])["login"] != login {
		t.Fatalf("kisbook CRUD read-back = %v, want login %s", read, login)
	}
	g.callKW(t, "res.users", "write", []any{[]any{cid}, map[string]any{"name": "Contract Probe 2"}}, nil)
	read = g.callKW(t, "res.users", "read", []any{[]any{cid}}, map[string]any{"fields": []any{"name"}}).([]any)
	if asMap(read[0])["name"] != "Contract Probe 2" {
		t.Fatalf("kisbook CRUD write not visible: %v", read)
	}
	g.callKW(t, "res.users", "unlink", []any{[]any{cid}}, nil)
	gone := g.callKW(t, "res.users", "search", []any{[]any{[]any{"login", "=", login}}}, nil)
	if arr, _ := gone.([]any); len(arr) != 0 {
		t.Fatalf("kisbook CRUD unlink left record: %v", gone)
	}
}
