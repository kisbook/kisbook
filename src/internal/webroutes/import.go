package webroutes

import (
	"fmt"
	"net/http"

	"kisbook/internal/orm"
)

// Import-by-external-id endpoint (F2): POST /web/import/load_records
// with JSON-RPC params {"records": [{"xmlid": "mod.name", "model": M,
// "values": {...}}, ...]}. Each record is upserted by xmlid (created
// when the xmlid is new, updated when it exists) inside one
// transaction. Result: {"ids": {xmlid: id, ...}} preserving request
// order semantics via the map keys.
//
// This is the engine-level load-by-xmlid API over HTTP; the OWL CSV
// import wizard (/web/import/upload + commit) is not implemented.

type importRecord struct {
	XMLID  string         `json:"xmlid"`
	Model  string         `json:"model"`
	Values map[string]any `json:"values"`
}

type importLoadParams struct {
	Records []importRecord `json:"records"`
}

func (s *Server) handleImportLoadRecords(w http.ResponseWriter, r *http.Request) {
	req, ok := parseRPC(r)
	if !ok {
		writeRPCError(w, nil, "builtins.ValueError", "invalid JSON-RPC request")
		return
	}
	_, _, uid, authed := s.authedSession(r)
	if !authed {
		writeRPCError(w, req.ID, "odoo.exceptions.AccessDenied", "Access Denied")
		return
	}
	var p importLoadParams
	if err := unmarshalParams(req.Params, &p); err != nil {
		writeRPCError(w, req.ID, "builtins.ValueError", err.Error())
		return
	}
	result, err := withEnvResult(s, uid, func(env *orm.Env) (any, error) {
		ids := map[string]any{}
		for _, rec := range p.Records {
			if rec.XMLID == "" || rec.Model == "" {
				return nil, fmt.Errorf("each import record needs xmlid and model")
			}
			id, err := env.UpsertByXMLID(rec.XMLID, rec.Model, orm.Attrs(rec.Values))
			if err != nil {
				return nil, fmt.Errorf("import %s (%s): %w", rec.XMLID, rec.Model, err)
			}
			ids[rec.XMLID] = id
		}
		if err := env.Flush(); err != nil {
			return nil, err
		}
		return map[string]any{"ids": ids}, nil
	})
	if err != nil {
		writeRPCError(w, req.ID, "builtins.ValueError", err.Error())
		return
	}
	writeRPCResult(w, req.ID, result)
}
