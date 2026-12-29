package orm

import (
	"fmt"
	"strings"
)

// Engine-level validation (Phase F1): required fields, selection
// membership, and UNIQUE constraints. Runs in Create (after defaults,
// before insert) and Write (before any Put, on merged candidates) so a
// failing call leaves the store untouched even without a transaction.

// requiredEmpty reports whether v counts as "no value" for required
// checks: nil, "" or false. Numeric 0 counts as present (a supplied
// value); boolean false counts as empty.
func requiredEmpty(v any) bool {
	if v == nil {
		return true
	}
	if b, ok := v.(bool); ok {
		return !b
	}
	if s, ok := v.(string); ok {
		return s == ""
	}
	return false
}

// validateFields checks required + selection rules for the given fields
// against candidate values. Computed fields are exempt from required
// (their values are produced by Flush, not by the caller).
func (e *Env) validateFields(m *Model, rec Attrs, onlyFields map[string]bool) error {
	for _, fn := range m.order {
		if onlyFields != nil && !onlyFields[fn] {
			continue
		}
		f := m.Fields[fn]
		_, isComputed := f.Attrs["compute"]
		v := rec[fn]
		if req, _ := f.Attrs["required"].(bool); req && !isComputed && requiredEmpty(v) {
			return NewUserError("%s.%s is required", m.Name, fn)
		}
		if f.Type == "selection" && !requiredEmpty(v) {
			if !validSelectionValue(selectionOptions(f), v) {
				return NewUserError("invalid selection value %q for %s.%s", fmt.Sprint(v), m.Name, fn)
			}
		}
	}
	return nil
}

func validSelectionValue(opts []SelectionOption, v any) bool {
	s, _ := v.(string)
	for _, o := range opts {
		if o.Value == s {
			return true
		}
	}
	return false
}

// uniqueEqual compares two stored values for uniqueness purposes:
// numeric-aware, many2one [id, display] unwrapped (valuesEqual rules
// except that 0 is a real value distinct from false/absent — callers
// skip empty candidate fields before comparing).
func uniqueEqual(a, b any) bool {
	if arr, ok := b.([]any); ok && len(arr) > 0 {
		b = arr[0]
	}
	if arr, ok := a.([]any); ok && len(arr) > 0 {
		a = arr[0]
	}
	if isNumeric(a) && isNumeric(b) {
		return ToFloat(a) == ToFloat(b)
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func (uc UniqueConstraint) name(model string) string {
	return "unique_" + strings.ReplaceAll(model, ".", "_") + "_" + strings.Join(uc.Fields, "_")
}

// validateUnique enforces the model's UNIQUE constraints for a candidate
// record (excludeID = 0 on create, the record's own id on write).
// Archived (active=false) records participate — SQL parity: un-archiving
// can never create a violation. A constraint is skipped when any of its
// fields is empty in the candidate (NULLs are distinct in SQL).
//
// Limitation: engine-level scan only. Concurrent transactions can both
// pass the check; a DB-level guarantee would need expression indexes
// created at schema init, which runs before LoadRegistry.
func (e *Env) validateUnique(m *Model, candidate Attrs, excludeID int) error {
	for _, uc := range m.unique {
		skip := false
		for _, fn := range uc.Fields {
			if requiredEmpty(candidate[fn]) {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		var ids []int
		first := uc.Fields[0]
		if v := candidate[first]; !requiredEmpty(v) {
			if raw, isArr := v.([]any); isArr && len(raw) > 0 {
				v = raw[0]
			}
			ids = e.Store.Search(m.Name, first, v)
		}
		if ids == nil {
			ids = e.AllIDs(m.Name)
		}
		for _, id := range ids {
			if id == excludeID {
				continue
			}
			other, ok := e.Store.Get(m.Name, id)
			if !ok {
				continue
			}
			match := true
			for _, fn := range uc.Fields {
				if !uniqueEqual(candidate[fn], other[fn]) {
					match = false
					break
				}
			}
			if match {
				msg := fmt.Sprintf("duplicate value violates unique constraint %s on %s (%s)",
					uc.name(m.Name), m.Name, strings.Join(uc.Fields, ", "))
				if _, hasActive := m.Fields["active"]; hasActive {
					if av, present := other["active"]; present && !avToBool(av) {
						msg += fmt.Sprintf(": matching record is archived (%s#%d)", m.Name, id)
					}
				}
				return NewUserError("%s", msg)
			}
		}
	}
	return nil
}

func avToBool(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return ToFloat(v) != 0
}
