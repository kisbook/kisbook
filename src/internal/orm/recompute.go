package orm

// Trigger execution: turns "field X changed on these records" into
// "recompute field Y on exactly these other records", batched,
// deduplicated and in dependency order.
//
//	Write/Create/Unlink -> mark(): queue affected computed fields
//	Flush               -> lowest rank first, one call per batch,
//	                       cascade mark() when a value really changed
//
// Rank = 1 + max rank of computed fields it depends on; cycles are
// rejected at registry load time.

import (
	"fmt"
	"sort"
)

// Search returns ids of model where field == val (used to follow one2many).
func (e *Env) Search(model, field string, val any) []int {
	return e.Store.Search(model, field, val)
}

func dedupe(ids []int) []int {
	seen := map[int]bool{}
	var out []int
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// pathModels returns the model at each position of a hop path:
// [root, model after hop 0, model after hop 1, ...].
func (r *Registry) pathModels(root string, hops []string) []*Model {
	out := []*Model{r.Models[root]}
	for _, seg := range hops {
		cur := out[len(out)-1]
		if cur == nil {
			return out
		}
		f := cur.Fields[seg]
		if f == nil {
			return out
		}
		co, _ := f.Attrs["comodel"].(string)
		out = append(out, r.Models[co])
	}
	return out
}

// affected maps records that were written (living at position t.Pos of the
// path) back to the records of the computed field's own model.
func (e *Env) affected(t Trigger, written []int) []int {
	hops := t.Path[:t.Pos]
	models := e.Reg.pathModels(t.Model, hops)
	if len(models) != len(hops)+1 {
		return nil
	}
	ids := written
	for j := len(hops) - 1; j >= 0; j-- {
		f := models[j].Fields[hops[j]]
		if f == nil {
			return nil
		}
		var next []int
		switch f.Type {
		case "one2many":
			inv, _ := f.Attrs["inverse"].(string)
			for _, id := range ids {
				if p, ok := ToInt(e.Read(models[j+1].Name, id, inv)); ok {
					next = append(next, p)
				}
			}
		case "many2one":
			for _, id := range ids {
				next = append(next, e.Search(models[j].Name, hops[j], id)...)
			}
		}
		ids = dedupe(next)
		if len(ids) == 0 {
			return nil
		}
	}
	return ids
}

func (e *Env) enqueue(k fieldKey, ids []int) {
	if e.todo == nil {
		e.todo = map[fieldKey]map[int]bool{}
	}
	if e.todo[k] == nil {
		e.todo[k] = map[int]bool{}
	}
	for _, id := range ids {
		e.todo[k][id] = true
	}
}

// mark queues every computed field that depends on model.field for ids.
func (e *Env) mark(model, field string, ids []int) {
	for _, t := range e.Reg.triggers[model+"."+field] {
		if aff := e.affected(t, ids); len(aff) > 0 {
			e.enqueue(fieldKey{t.Model, t.Field}, aff)
		}
	}
}

// Write updates fields on records and queues dependent recomputes and
// constraints. Nothing is recomputed until Flush.
func (e *Env) Write(model string, ids []int, vals Attrs) error {
	m := e.Reg.Models[model]
	if m == nil {
		return fmt.Errorf("unknown model %q", model)
	}
	for _, id := range ids {
		if !e.exists(model, id) {
			return fmt.Errorf("%s#%d does not exist", model, id)
		}
	}
	for field := range vals {
		if _, ok := m.Fields[field]; !ok {
			return fmt.Errorf("%s has no field %q", model, field)
		}
	}
	// Validate merged candidates before any Put: required/selection
	// only for written fields, UNIQUE on the full merged record.
	onlyWritten := map[string]bool{}
	for field := range vals {
		onlyWritten[field] = true
	}
	for _, id := range ids {
		candidate, _ := e.Store.Get(model, id)
		for field, v := range vals {
			candidate[field] = v
		}
		if err := e.validateFields(m, candidate, onlyWritten); err != nil {
			return err
		}
		if err := e.validateUnique(m, candidate, id); err != nil {
			return err
		}
	}
	for field, v := range vals {
		// Mark before AND after: moving a line from order A to order B must
		// recompute both A (old value) and B (new value).
		e.mark(model, field, ids)
		for _, id := range ids {
			rec, _ := e.Store.Get(model, id)
			rec[field] = v
			if err := e.Store.Put(model, id, rec); err != nil {
				return err
			}
		}
		e.mark(model, field, ids)
	}
	// Audit stamp.
	if _, hasWriteDate := m.Fields["write_date"]; hasWriteDate {
		for _, id := range ids {
			rec, _ := e.Store.Get(model, id)
			rec["write_date"] = nowUTC()
			if e.UID != 0 {
				rec["write_uid"] = e.UID
			}
			if err := e.Store.Put(model, id, rec); err != nil {
				return err
			}
		}
	}
	e.queueConstraints(model, stringKeys(vals), ids)
	return nil
}

// Create inserts a record, applying field defaults (including DefaultFn)
// for fields the caller did not supply, and queues recomputes/constraints.
func (e *Env) Create(model string, vals Attrs) (int, error) {
	m := e.Reg.Models[model]
	if m == nil {
		return 0, fmt.Errorf("unknown model %q", model)
	}
	rec := Attrs{}
	for field, v := range vals {
		if _, ok := m.Fields[field]; !ok {
			return 0, fmt.Errorf("%s has no field %q", model, field)
		}
		rec[field] = v
	}
	for _, fn := range m.order {
		if _, given := vals[fn]; given {
			continue
		}
		if d, ok := m.Fields[fn].Attrs["default"]; ok {
			if f, isFn := d.(DefaultFn); isFn {
				d = f(e)
			}
			rec[fn] = d
		}
	}
	if _, ok := m.Fields["create_date"]; ok {
		if _, given := rec["create_date"]; !given {
			rec["create_date"] = nowUTC()
		}
	}
	if _, ok := m.Fields["write_date"]; ok {
		if _, given := rec["write_date"]; !given {
			rec["write_date"] = nowUTC()
		}
	}
	if e.UID != 0 {
		if _, ok := m.Fields["create_uid"]; ok {
			if _, given := rec["create_uid"]; !given {
				rec["create_uid"] = e.UID
			}
		}
		if _, ok := m.Fields["write_uid"]; ok {
			if _, given := rec["write_uid"]; !given {
				rec["write_uid"] = e.UID
			}
		}
	}
	// Validate (required/selection/UNIQUE) before allocating an id or
	// persisting anything: a rejected create leaves no trace.
	if err := e.validateFields(m, rec, nil); err != nil {
		return 0, err
	}
	if err := e.validateUnique(m, rec, 0); err != nil {
		return 0, err
	}
	id, err := e.Store.NextID(model)
	if err != nil {
		return 0, err
	}
	if err := e.Store.Put(model, id, rec); err != nil {
		return 0, err
	}
	for field := range vals {
		e.mark(model, field, []int{id})
	}
	for _, fn := range m.order { // stored computed fields start dirty
		if _, ok := m.Fields[fn].Attrs["compute"]; ok {
			e.enqueue(fieldKey{model, fn}, []int{id})
		}
	}
	e.queueConstraints(model, stringKeys(rec), []int{id})
	return id, nil
}

// resolveOnDelete returns the effective referential action for a
// many2one field: the explicit ondelete attr, else the locked default —
// set null for optional fields, restrict for required fields.
func resolveOnDelete(f *Field) string {
	if od, _ := f.Attrs["ondelete"].(string); od != "" {
		return od
	}
	if req, _ := f.Attrs["required"].(bool); req {
		return "restrict"
	}
	return "set null"
}

// Unlink deletes records after resolving dependents (inverse values are
// still needed to queue recomputes on the parent side).
//
// Referential actions are honored for every many2one pointing at a
// deleted record: cascade deletes referencing records (recursively,
// cycle-safe), set null clears the reference, restrict aborts the whole
// unlink before anything is deleted, no action leaves the reference
// dangling. Many2many id lists pointing at deleted records are cleaned.
func (e *Env) Unlink(model string, ids []int) error {
	if e.Reg.Models[model] == nil {
		return fmt.Errorf("unknown model %q", model)
	}
	ids = dedupe(ids)

	// --- closure: collect every record that must go -----------------
	deletion := map[string]map[int]bool{}
	markForDeletion := func(m string, id int) bool {
		if deletion[m] == nil {
			deletion[m] = map[int]bool{}
		}
		if deletion[m][id] {
			return false
		}
		deletion[m][id] = true
		return true
	}
	type pair struct {
		model string
		id    int
	}
	var queue []pair
	for _, id := range ids {
		if e.exists(model, id) && markForDeletion(model, id) {
			queue = append(queue, pair{model, id})
		}
	}
	// set-null work: model -> field -> referencing record ids
	setNulls := map[string]map[string][]int{}
	addSetNull := func(m, field string, id int) {
		if setNulls[m] == nil {
			setNulls[m] = map[string][]int{}
		}
		setNulls[m][field] = append(setNulls[m][field], id)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, rmName := range e.Reg.sortedModelNames() {
			rm := e.Reg.Models[rmName]
			for _, fn := range rm.order {
				rf := rm.Fields[fn]
				if rf.Type != "many2one" {
					continue
				}
				co, _ := rf.Attrs["comodel"].(string)
				if co != cur.model {
					continue
				}
				refs := e.Search(rmName, fn, cur.id)
				switch resolveOnDelete(rf) {
				case "cascade":
					for _, rid := range refs {
						if markForDeletion(rmName, rid) {
							queue = append(queue, pair{rmName, rid})
						}
					}
				case "set null":
					for _, rid := range refs {
						if !deletion[rmName][rid] {
							addSetNull(rmName, fn, rid)
						}
					}
				case "restrict":
					for _, rid := range refs {
						if !deletion[rmName][rid] {
							return NewUserError(
								"cannot delete %s#%d: still referenced by %s.%s (record #%d)",
								cur.model, cur.id, rmName, fn, rid)
						}
					}
				case "no action":
					// Deliberately leave dangling references.
				}
			}
		}
	}

	// --- apply set-nulls (before deletion, so recompute marks on the
	// referencing side see live records; targets may already be doomed)
	for mName, fields := range setNulls {
		for field, refIDs := range fields {
			var live []int
			for _, rid := range dedupe(refIDs) {
				if !deletion[mName][rid] && e.exists(mName, rid) {
					live = append(live, rid)
				}
			}
			if len(live) == 0 {
				continue
			}
			if err := e.Write(mName, live, Attrs{field: false}); err != nil {
				return err
			}
		}
	}

	// --- clean many2many lists pointing at deleted records ----------
	for _, rmName := range e.Reg.sortedModelNames() {
		rm := e.Reg.Models[rmName]
		for _, fn := range rm.order {
			rf := rm.Fields[fn]
			if rf.Type != "many2many" {
				continue
			}
			co, _ := rf.Attrs["comodel"].(string)
			if len(deletion[co]) == 0 {
				continue
			}
			byRecord := map[int][]int{}
			for rid, rec := range e.Store.All(rmName) {
				if deletion[rmName][rid] {
					continue
				}
				cur := NormalizeIDs(rec[fn])
				var kept []int
				for _, cid := range cur {
					if !deletion[co][cid] {
						kept = append(kept, cid)
					}
				}
				if len(kept) != len(cur) {
					byRecord[rid] = kept
				}
			}
			// Group records by identical kept-list is overkill; write
			// per record (lists are small in practice).
			for rid, kept := range byRecord {
				if kept == nil {
					kept = []int{}
				}
				if err := e.Write(rmName, []int{rid}, Attrs{fn: kept}); err != nil {
					return err
				}
			}
		}
	}

	// --- mark dependents, then delete the whole closure -------------
	for mName, idSet := range deletion {
		m := e.Reg.Models[mName]
		var delIDs []int
		for id := range idSet {
			delIDs = append(delIDs, id)
		}
		sort.Ints(delIDs)
		for _, fn := range m.order {
			e.mark(mName, fn, delIDs)
		}
		for _, id := range delIDs {
			if err := e.Store.Delete(mName, id); err != nil {
				return err
			}
		}
		for k := range e.todo { // deleted records never get recomputed
			if k.Model == mName {
				for _, id := range delIDs {
					delete(e.todo[k], id)
				}
			}
		}
	}
	e.cleanupOrphanXMLIDs(deletion)
	return nil
}

// cleanupOrphanXMLIDs deletes ir.model.data rows whose target record
// was just deleted (F2 hygiene). Store-level deletes: no recursive
// unlink/ondelete semantics for the xmlid rows themselves.
func (e *Env) cleanupOrphanXMLIDs(deletion map[string]map[int]bool) {
	if e.Reg.Models[XMLIDModel] == nil {
		return
	}
	for model, idSet := range deletion {
		if model == XMLIDModel || len(idSet) == 0 {
			continue
		}
		for _, xid := range e.Store.Search(XMLIDModel, "model", model) {
			rec, ok := e.Store.Get(XMLIDModel, xid)
			if !ok {
				continue
			}
			if resID, ok := ToInt(rec["res_id"]); ok && idSet[resID] {
				_ = e.Store.Delete(XMLIDModel, xid)
			}
		}
	}
}

// Flush drains pending recomputes in rank order (one batched call per
// field), cascading on real changes, then runs queued constraints.
func (e *Env) Flush() error {
	for rounds := 0; len(e.todo) > 0; rounds++ {
		if rounds > 10000 {
			return fmt.Errorf("recompute did not converge")
		}
		keys := make([]fieldKey, 0, len(e.todo))
		for k := range e.todo {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			ri, rj := e.Reg.rank[keys[i]], e.Reg.rank[keys[j]]
			if ri != rj {
				return ri < rj
			}
			if keys[i].Model != keys[j].Model {
				return keys[i].Model < keys[j].Model
			}
			return keys[i].Field < keys[j].Field
		})
		k := keys[0]
		set := e.todo[k]
		delete(e.todo, k)
		var ids []int
		for id := range set {
			if e.exists(k.Model, id) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			continue
		}
		sort.Ints(ids)
		if err := e.recompute(k, ids); err != nil {
			return err
		}
	}
	return e.runConstraints()
}

// recompute runs the compute method once for the whole batch. By convention
// it returns map[int]any (record id -> new value).
func (e *Env) recompute(k fieldKey, ids []int) error {
	m := e.Reg.Models[k.Model]
	if m == nil {
		return fmt.Errorf("unknown model %q", k.Model)
	}
	f := m.Fields[k.Field]
	if f == nil {
		return fmt.Errorf("%s has no field %q", k.Model, k.Field)
	}
	method, _ := f.Attrs["compute"].(string)
	if method == "" {
		return fmt.Errorf("%s.%s has no compute method", k.Model, k.Field)
	}
	e.Computes = append(e.Computes, fmt.Sprintf("%s.%s%v", k.Model, k.Field, ids))
	res, err := e.Invoke(k.Model, ids, method)
	if err != nil {
		return err
	}
	vals, ok := res.(map[int]any)
	if !ok {
		return fmt.Errorf("%s must return map[int]any", method)
	}
	var changed []int
	for _, id := range ids {
		rec, exists := e.Store.Get(k.Model, id)
		if !exists {
			continue
		}
		if rec[k.Field] != vals[id] {
			rec[k.Field] = vals[id]
			if err := e.Store.Put(k.Model, id, rec); err != nil {
				return err
			}
			changed = append(changed, id)
		}
	}
	if len(changed) > 0 { // cascade only when the value really changed
		e.mark(k.Model, k.Field, changed)
		e.queueConstraints(k.Model, []string{k.Field}, changed)
	}
	return nil
}
