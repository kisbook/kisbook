package webroutes

import (
	"encoding/json"
	"net/http"
	"testing"
)

func importCall(t *testing.T, mux http.Handler, cookie *http.Cookie, params string) (map[string]any, map[string]any) {
	t.Helper()
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = []*http.Cookie{cookie}
	}
	rec := rpc(mux, "/web/import/load_records", "call", params, cookies)
	var envelope struct {
		Result map[string]any `json:"result"`
		Error  map[string]any `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("import envelope: %v (%s)", err, rec.Body.String())
	}
	return envelope.Result, envelope.Error
}

func TestImportLoadRecordsByXMLID(t *testing.T) {
	_, mux, cookie, newEnv := seedAndLogin(t)

	result, errMap := importCall(t, mux, cookie, `{"records":[{"xmlid":"imp.book1","model":"test.book","values":{"title":"Imported"}}]}`)
	if errMap != nil {
		t.Fatalf("first import: %v", errMap)
	}
	ids := result["ids"].(map[string]any)
	firstID := ids["imp.book1"]
	if firstID == nil {
		t.Fatalf("no id returned: %v", result)
	}
	// Same xmlid again -> update in place, same id.
	result, errMap = importCall(t, mux, cookie, `{"records":[{"xmlid":"imp.book1","model":"test.book","values":{"title":"Imported v2"}}]}`)
	if errMap != nil {
		t.Fatalf("second import: %v", errMap)
	}
	secondID := result["ids"].(map[string]any)["imp.book1"]
	if secondID != firstID {
		t.Fatalf("xmlid upsert ids differ: %v vs %v", firstID, secondID)
	}
	env := newEnv()
	id := int(firstID.(float64))
	if got := env.Read("test.book", id, "title"); got != "Imported v2" {
		t.Fatalf("title after re-import = %v, want 'Imported v2'", got)
	}
	// Xmlid resolves.
	if _, resID, ok := env.XMLIDLookup("imp.book1"); !ok || resID != id {
		t.Fatalf("xmlid lookup = %d ok=%v, want %d", resID, ok, id)
	}
	// Unauthenticated request is rejected.
	_, errMap = importCall(t, mux, nil, `{"records":[]}`)
	if errMap == nil {
		t.Fatal("unauthenticated import accepted")
	}
}
