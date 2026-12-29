package orm

import (
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Generic data-file loader (Phase F2): loads manifest Data/Demo files
// (XML and CSV) with Odoo-style xmlid upsert semantics. This replaces
// the per-addon hand-written seeders (formerly simple_task/views.go).
//
// XML subset: <odoo>/<data> wrappers (noupdate="1" on either), <record>,
// <menuitem>, <template> (requires an ir.template model — deferred to
// the mail phase; explicit error otherwise), <asset> (explicit error
// until per-addon assets land). Fields support literal text, ref="xmlid",
// and a restricted eval grammar (see evalParser — deliberately NOT
// Python evaluation: no operators, no names except ref()).
//
// CSV subset: header "id,<field>,<field>:id,..." where :id (or /id)
// columns resolve external ids. Values are converted by field type.
//
// Upsert semantics: a record whose xmlid already exists is Written with
// the file's values (one2many create-commands in eval are NOT replayed
// on update — they would duplicate children). Under noupdate="1",
// existing records are skipped entirely. New records are Created and
// their xmlid registered in ir.model.data.

// LoadDataFile loads one data file (.xml or .csv by suffix) for the
// given module and flushes computed fields/constraints afterwards.
func LoadDataFile(env *Env, module, path string, content []byte) error {
	l := &dataLoader{
		env:     env,
		module:  module,
		refs:    map[string]dataRef{},
		csvPath: path,
	}
	var err error
	switch {
	case strings.HasSuffix(strings.ToLower(path), ".xml"):
		err = l.loadXML(content)
	case strings.HasSuffix(strings.ToLower(path), ".csv"):
		err = l.loadCSV(content)
	default:
		err = fmt.Errorf("unsupported data file extension (want .xml or .csv)")
	}
	if err != nil {
		return fmt.Errorf("%s (%s): %w", path, module, err)
	}
	return env.Flush()
}

// UpsertByXMLID creates or updates the record identified by xmlid
// ("module.name"), registering the xmlid on creation. This is the
// loading-by-external-id API (Odoo's load/_load_records equivalent at
// engine level) also used by the HTTP import endpoint.
func (e *Env) UpsertByXMLID(xmlid, model string, vals Attrs) (int, error) {
	mod, name, ok := splitXMLID(xmlid)
	if !ok {
		return 0, fmt.Errorf("invalid xmlid %q (want module.name)", xmlid)
	}
	normalized := Attrs{}
	if m := e.Reg.Models[model]; m != nil {
		for field, v := range vals {
			fd := m.Fields[field]
			if fd == nil {
				return 0, fmt.Errorf("%s has no field %q", model, field)
			}
			if fd.Type == "many2many" || fd.Type == "one2many" {
				v = NormalizeIDs(v)
			}
			normalized[field] = v
		}
	} else {
		return 0, fmt.Errorf("unknown model %q", model)
	}
	if foundModel, id, found := e.XMLIDLookup(xmlid); found {
		if foundModel != model {
			return 0, fmt.Errorf("xmlid %s points to %s, not %s", xmlid, foundModel, model)
		}
		if len(normalized) > 0 {
			if err := e.Write(model, []int{id}, normalized); err != nil {
				return 0, err
			}
		}
		return id, nil
	}
	id, err := e.Create(model, normalized)
	if err != nil {
		return 0, err
	}
	if err := e.RegisterXMLID(mod, name, model, id); err != nil {
		return 0, err
	}
	return id, nil
}

func splitXMLID(xmlid string) (module, name string, ok bool) {
	i := strings.Index(xmlid, ".")
	if i <= 0 || i == len(xmlid)-1 {
		return "", "", false
	}
	return xmlid[:i], xmlid[i+1:], true
}

// ---------------------------------------------------------------------
// minimal XML tree (same shape as the webroutes view parser)
// ---------------------------------------------------------------------

type dataXMLAttr struct{ Name, Value string }

type dataXMLNode struct {
	Name     string
	Attrs    []dataXMLAttr
	Children []*dataXMLNode
	Text     string
}

func (n *dataXMLNode) attr(name string) string {
	for _, a := range n.Attrs {
		if a.Name == name {
			return a.Value
		}
	}
	return ""
}

func parseDataXML(content string) (*dataXMLNode, error) {
	dec := xml.NewDecoder(strings.NewReader(content))
	root := &dataXMLNode{Name: "#root"}
	stack := []*dataXMLNode{root}
	for {
		tok, err := dec.Token()
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			node := &dataXMLNode{Name: t.Name.Local}
			for _, a := range t.Attr {
				node.Attrs = append(node.Attrs, dataXMLAttr{a.Name.Local, a.Value})
			}
			parent := stack[len(stack)-1]
			parent.Children = append(parent.Children, node)
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			stack[len(stack)-1].Text += string(t)
		}
	}
	return root, nil
}

func (n *dataXMLNode) serialize() string {
	var b strings.Builder
	b.WriteString("<" + n.Name)
	for _, a := range n.Attrs {
		var buf bytes.Buffer
		_ = xml.EscapeText(&buf, []byte(a.Value))
		b.WriteString(" " + a.Name + `="` + strings.ReplaceAll(buf.String(), `"`, "&quot;") + `"`)
	}
	text := strings.TrimSpace(n.Text)
	if len(n.Children) == 0 && text == "" {
		b.WriteString("/>")
		return b.String()
	}
	b.WriteString(">")
	if text != "" {
		var buf bytes.Buffer
		_ = xml.EscapeText(&buf, []byte(text))
		b.WriteString(buf.String())
	}
	for _, c := range n.Children {
		b.WriteString(c.serialize())
	}
	b.WriteString("</" + n.Name + ">")
	return b.String()
}

func (n *dataXMLNode) innerXML() string {
	var b strings.Builder
	for _, c := range n.Children {
		b.WriteString(c.serialize())
	}
	return b.String()
}

// ---------------------------------------------------------------------
// loader core
// ---------------------------------------------------------------------

type dataRef struct {
	model string
	id    int
}

type dataLoader struct {
	env     *Env
	module  string
	refs    map[string]dataRef // raw id and full xmlid -> loaded record
	csvPath string             // manifest-relative path, for the CSV model-name convention
}

func pathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func (l *dataLoader) addRef(rawID string, ref dataRef) {
	l.refs[rawID] = ref
	mod, name, ok := splitXMLID(rawID)
	if !ok {
		mod, name = l.module, rawID
	}
	l.refs[mod+"."+name] = ref
}

func (l *dataLoader) resolveRef(ref string) (dataRef, error) {
	if r, ok := l.refs[ref]; ok {
		return r, nil
	}
	if mod, name, ok := splitXMLID(ref); ok {
		if mname, id, found := l.env.XMLIDLookup(mod + "." + name); found {
			return dataRef{mname, id}, nil
		}
	} else if mname, id, found := l.env.XMLIDLookup(l.module + "." + ref); found {
		return dataRef{mname, id}, nil
	}
	// Legacy fallback (pre-xmlid seeded records): the admin user.
	if ref == "base.user_admin" && l.env.Reg.Models["res.users"] != nil {
		if ids := l.env.Store.Search("res.users", "login", "admin"); len(ids) > 0 {
			return dataRef{"res.users", ids[0]}, nil
		}
	}
	return dataRef{}, fmt.Errorf("unknown ref %q", ref)
}

func (l *dataLoader) loadXML(content []byte) error {
	root, err := parseDataXML(string(content))
	if err != nil {
		return fmt.Errorf("parse xml: %w", err)
	}
	return l.walkXML(root, false)
}

func (l *dataLoader) walkXML(n *dataXMLNode, noupdate bool) error {
	for _, c := range n.Children {
		nu := noupdate || c.attr("noupdate") == "1"
		switch c.Name {
		case "odoo", "data":
			if err := l.walkXML(c, nu); err != nil {
				return err
			}
		case "record":
			if err := l.loadRecord(c, nu); err != nil {
				return fmt.Errorf("record %s: %w", c.attr("id"), err)
			}
		case "menuitem":
			if err := l.loadMenu(c, nu); err != nil {
				return fmt.Errorf("menuitem %s: %w", c.attr("id"), err)
			}
		case "template":
			if err := l.loadTemplate(c, nu); err != nil {
				return fmt.Errorf("template %s: %w", c.attr("id"), err)
			}
		case "asset":
			return fmt.Errorf("asset data tag not supported yet (per-addon assets are a later phase)")
		case "function":
			return fmt.Errorf("function data tag not supported (no dynamic code execution by design)")
		default:
			if err := l.walkXML(c, nu); err != nil {
				return err
			}
		}
	}
	return nil
}

func (l *dataLoader) existingByXMLID(rawID, model string) (int, bool, error) {
	mod, name, ok := splitXMLID(rawID)
	if !ok {
		mod, name = l.module, rawID
	}
	if foundModel, id, found := l.env.XMLIDLookup(mod + "." + name); found {
		if foundModel != model {
			return 0, false, fmt.Errorf("xmlid %s.%s points to %s, not %s", mod, name, foundModel, model)
		}
		return id, true, nil
	}
	// Same-session refs (record loaded moments ago under a raw id).
	if r, inSession := l.refs[rawID]; inSession && r.model == model {
		return r.id, true, nil
	}
	return 0, false, nil
}

func (l *dataLoader) registerXMLID(rawID, model string, id int) error {
	mod, name, ok := splitXMLID(rawID)
	if !ok {
		mod, name = l.module, rawID
	}
	if l.env.Reg.Models[XMLIDModel] == nil {
		return nil
	}
	return l.env.RegisterXMLID(mod, name, model, id)
}

type dataEvalField struct {
	fd  *Field
	cmd any
}

func (l *dataLoader) loadRecord(n *dataXMLNode, noupdate bool) error {
	rawID := n.attr("id")
	model := n.attr("model")
	if model == "" {
		return fmt.Errorf("record without model")
	}
	m := l.env.Reg.Models[model]
	if m == nil {
		return fmt.Errorf("unknown model %q", model)
	}
	existingID, exists, err := l.existingByXMLID(rawID, model)
	if err != nil {
		return err
	}
	if exists && noupdate {
		if rawID != "" {
			l.addRef(rawID, dataRef{model, existingID})
		}
		return nil
	}

	vals := Attrs{}
	var evalFields []dataEvalField
	for _, f := range n.Children {
		if f.Name != "field" {
			continue
		}
		fieldName := f.attr("name")
		// View arch: stored in arch_base (the ir.ui.view schema field).
		if model == "ir.ui.view" && fieldName == "arch" {
			vals["arch_base"] = f.innerXML()
			continue
		}
		fd := m.Fields[fieldName]
		if fd == nil {
			return fmt.Errorf("%s has no field %q", model, fieldName)
		}
		if expr := f.attr("eval"); expr != "" {
			parsed, err := l.parseEval(expr)
			if err != nil {
				return fmt.Errorf("field %s eval: %w", fieldName, err)
			}
			if fd.Type == "many2many" || fd.Type == "one2many" {
				evalFields = append(evalFields, dataEvalField{fd, parsed})
			} else {
				v, err := l.convertEvalScalar(fd, parsed)
				if err != nil {
					return fmt.Errorf("field %s eval: %w", fieldName, err)
				}
				vals[fieldName] = v
			}
			continue
		}
		if ref := f.attr("ref"); ref != "" {
			r, err := l.resolveRef(ref)
			if err != nil {
				return fmt.Errorf("field %s: %w", fieldName, err)
			}
			vals[fieldName] = r.id
			continue
		}
		v, err := l.convertTextValue(fd, strings.TrimSpace(f.Text), f.innerXML())
		if err != nil {
			return fmt.Errorf("field %s: %w", fieldName, err)
		}
		vals[fieldName] = v
	}

	var id int
	isUpdate := exists
	if exists {
		if len(vals) > 0 {
			if err := l.env.Write(model, []int{existingID}, vals); err != nil {
				return err
			}
		}
		id = existingID
	} else {
		newID, err := l.env.Create(model, vals)
		if err != nil {
			return err
		}
		id = newID
	}
	for _, ef := range evalFields {
		if err := l.applyEvalCommands(model, id, ef.fd, ef.cmd, isUpdate); err != nil {
			return fmt.Errorf("field %s eval: %w", ef.fd.Name, err)
		}
	}
	if rawID != "" {
		if err := l.registerXMLID(rawID, model, id); err != nil {
			return err
		}
		l.addRef(rawID, dataRef{model, id})
	}
	return nil
}

func (l *dataLoader) loadMenu(n *dataXMLNode, noupdate bool) error {
	const model = "ir.ui.menu"
	if l.env.Reg.Models[model] == nil {
		return fmt.Errorf("ir.ui.menu model not registered")
	}
	rawID := n.attr("id")
	existingID, exists, err := l.existingByXMLID(rawID, model)
	if err != nil {
		return err
	}
	if exists && noupdate {
		if rawID != "" {
			l.addRef(rawID, dataRef{model, existingID})
		}
		return nil
	}
	vals := Attrs{}
	if v := n.attr("name"); v != "" {
		vals["name"] = v
	}
	if v := n.attr("sequence"); v != "" {
		seq, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("bad sequence %q", v)
		}
		vals["sequence"] = seq
	}
	if parent := n.attr("parent"); parent != "" {
		r, err := l.resolveRef(parent)
		if err != nil {
			return fmt.Errorf("parent: %w", err)
		}
		vals["parent_id"] = r.id
	}
	if action := n.attr("action"); action != "" {
		r, err := l.resolveRef(action)
		if err != nil {
			return fmt.Errorf("action: %w", err)
		}
		vals["action"] = fmt.Sprintf("%s,%d", r.model, r.id)
	}
	if v := n.attr("web_icon"); v != "" {
		vals["web_icon"] = v
	}

	var id int
	if exists {
		if len(vals) > 0 {
			if err := l.env.Write(model, []int{existingID}, vals); err != nil {
				return err
			}
		}
		id = existingID
	} else {
		newID, err := l.env.Create(model, vals)
		if err != nil {
			return err
		}
		id = newID
	}
	if rawID != "" {
		if err := l.registerXMLID(rawID, model, id); err != nil {
			return err
		}
		l.addRef(rawID, dataRef{model, id})
	}
	return nil
}

func (l *dataLoader) loadTemplate(n *dataXMLNode, noupdate bool) error {
	const model = "ir.template"
	m := l.env.Reg.Models[model]
	if m == nil {
		return fmt.Errorf("ir.template model not registered (templates are a later phase)")
	}
	rawID := n.attr("id")
	vals := Attrs{}
	if _, ok := m.Fields["name"]; ok {
		vals["name"] = rawID
	}
	for _, candidate := range []string{"arch", "arch_base", "text", "code"} {
		if _, ok := m.Fields[candidate]; ok {
			vals[candidate] = n.innerXML()
			break
		}
	}
	existingID, exists, err := l.existingByXMLID(rawID, model)
	if err != nil {
		return err
	}
	if exists && noupdate {
		l.addRef(rawID, dataRef{model, existingID})
		return nil
	}
	var id int
	if exists {
		if len(vals) > 0 {
			if err := l.env.Write(model, []int{existingID}, vals); err != nil {
				return err
			}
		}
		id = existingID
	} else {
		newID, err := l.env.Create(model, vals)
		if err != nil {
			return err
		}
		id = newID
	}
	if rawID != "" {
		if err := l.registerXMLID(rawID, model, id); err != nil {
			return err
		}
		l.addRef(rawID, dataRef{model, id})
	}
	return nil
}

// ---------------------------------------------------------------------
// value conversion
// ---------------------------------------------------------------------

func (l *dataLoader) convertTextValue(fd *Field, text, inner string) (any, error) {
	switch fd.Type {
	case "integer":
		n, err := strconv.Atoi(text)
		if err != nil {
			return nil, fmt.Errorf("bad integer %q for field %s", text, fd.Name)
		}
		return n, nil
	case "float", "monetary":
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("bad float %q for field %s", text, fd.Name)
		}
		return f, nil
	case "boolean":
		return text == "1" || strings.EqualFold(text, "true"), nil
	default:
		if inner != "" && (fd.Type == "text" || fd.Type == "char") {
			return inner, nil
		}
		return text, nil
	}
}

func (l *dataLoader) convertEvalScalar(fd *Field, v any) (any, error) {
	if r, isRef := v.(evalRefID); isRef {
		id, err := strconv.Atoi(string(r))
		if err != nil {
			return nil, err
		}
		return id, nil
	}
	switch fd.Type {
	case "integer":
		return int(ToFloat(v)), nil
	case "float", "monetary":
		return ToFloat(v), nil
	case "boolean":
		if b, ok := v.(bool); ok {
			return b, nil
		}
		return ToFloat(v) != 0, nil
	default:
		return v, nil
	}
}

// applyEvalCommands applies x2many command lists from data-file eval.
// On update (isUpdate), one2many creates are skipped: replaying them
// would duplicate children; many2many link/set are idempotent.
func (l *dataLoader) applyEvalCommands(model string, id int, fd *Field, cmd any, isUpdate bool) error {
	cmds, ok := cmd.([]any)
	if !ok {
		return fmt.Errorf("eval for field %s must be a command list", fd.Name)
	}
	comodel, _ := fd.Attrs["comodel"].(string)
	resolveVal := func(v any) any {
		if r, isRef := v.(evalRefID); isRef {
			rid, _ := strconv.Atoi(string(r))
			return rid
		}
		return v
	}
	resolveID := func(v any) (int, error) {
		if r, isRef := v.(evalRefID); isRef {
			return strconv.Atoi(string(r))
		}
		return int(ToFloat(v)), nil
	}

	switch fd.Type {
	case "many2many":
		list := []int{}
		if isUpdate {
			// Link commands merge into the existing set; a set (6)
			// command below replaces it.
			list = NormalizeIDs(l.env.Read(model, id, fd.Name))
		}
		created := []int{}
		for _, c := range cmds {
			tuple, ok := c.([]any)
			if !ok || len(tuple) < 1 {
				return fmt.Errorf("bad many2many command %v", c)
			}
			switch int(ToFloat(tuple[0])) {
			case 0: // create + link
				if isUpdate {
					continue
				}
				if len(tuple) < 3 {
					return fmt.Errorf("many2many create command needs a values dict")
				}
				dict, ok := tuple[2].(map[string]any)
				if !ok {
					return fmt.Errorf("many2many create command needs a dict")
				}
				vals := Attrs{}
				for k, v := range dict {
					vals[k] = resolveVal(v)
				}
				newID, err := l.env.Create(comodel, vals)
				if err != nil {
					return err
				}
				created = append(created, newID)
				list = append(list, newID)
			case 4: // link
				if len(tuple) < 2 {
					return fmt.Errorf("link command needs a record id")
				}
				rid, err := resolveID(tuple[1])
				if err != nil {
					return fmt.Errorf("link command: %w", err)
				}
				list = append(list, rid)
			case 6: // set
				if len(tuple) < 3 {
					return fmt.Errorf("set command needs an id list")
				}
				list = []int{}
				if arr, ok := tuple[2].([]any); ok {
					for _, x := range arr {
						rid, err := resolveID(x)
						if err != nil {
							return fmt.Errorf("set command: %w", err)
						}
						list = append(list, rid)
					}
				}
			default:
				return fmt.Errorf("unsupported many2many eval command %v (only 0, 4 and 6)", tuple[0])
			}
		}
		_ = created
		sort.Ints(list)
		list = dedupe(list)
		return l.env.Write(model, []int{id}, Attrs{fd.Name: list})
	case "one2many":
		if isUpdate {
			return nil // never replay creates on update
		}
		inverse, _ := fd.Attrs["inverse"].(string)
		for _, c := range cmds {
			tuple, ok := c.([]any)
			if !ok || len(tuple) < 1 {
				return fmt.Errorf("bad one2many command %v", c)
			}
			switch int(ToFloat(tuple[0])) {
			case 0: // create child via inverse
				if len(tuple) < 3 {
					return fmt.Errorf("bad one2many create command %v", c)
				}
				dict, ok := tuple[2].(map[string]any)
				if !ok {
					return fmt.Errorf("one2many create command needs a dict")
				}
				vals := Attrs{inverse: id}
				for k, v := range dict {
					vals[k] = resolveVal(v)
				}
				if _, err := l.env.Create(comodel, vals); err != nil {
					return err
				}
			case 4: // link: point child's inverse at this record
				if len(tuple) < 2 {
					return fmt.Errorf("link command needs a record id")
				}
				rid, err := resolveID(tuple[1])
				if err != nil {
					return fmt.Errorf("link command: %w", err)
				}
				if err := l.env.Write(comodel, []int{rid}, Attrs{inverse: id}); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported one2many eval command %v (only 0 and 4)", tuple[0])
			}
		}
		return nil
	default:
		return fmt.Errorf("eval not supported for field type %q", fd.Type)
	}
}

// ---------------------------------------------------------------------
// restricted eval literal parser (NOT Python evaluation)
// Supports: lists/tuples, dicts with string keys and scalar values,
// numbers, strings, and ref('xmlid') calls. Anything else is an error.
// ---------------------------------------------------------------------

type evalRefID string

type evalParser struct {
	s   string
	pos int
	l   *dataLoader
}

func (l *dataLoader) parseEval(expr string) (any, error) {
	p := &evalParser{s: expr, l: l}
	v, err := p.parseValue()
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos != len(p.s) {
		return nil, fmt.Errorf("trailing characters in eval %q", expr)
	}
	return v, nil
}

func (p *evalParser) skipWS() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t' || p.s[p.pos] == '\n') {
		p.pos++
	}
}

func (p *evalParser) parseValue() (any, error) {
	p.skipWS()
	if p.pos >= len(p.s) {
		return nil, fmt.Errorf("unexpected end of eval")
	}
	switch c := p.s[p.pos]; {
	case c == '[' || c == '(':
		closeCh := byte(']')
		if c == '(' {
			closeCh = ')'
		}
		p.pos++
		var elems []any
		for {
			p.skipWS()
			if p.pos < len(p.s) && p.s[p.pos] == closeCh {
				p.pos++
				if elems == nil {
					elems = []any{}
				}
				return elems, nil
			}
			v, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			elems = append(elems, v)
			p.skipWS()
			if p.pos < len(p.s) && p.s[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.s) && p.s[p.pos] == closeCh {
				p.pos++
				return elems, nil
			}
			return nil, fmt.Errorf("expected ',' or %q in eval at %d", closeCh, p.pos)
		}
	case c == '{':
		p.pos++
		out := map[string]any{}
		for {
			p.skipWS()
			if p.pos < len(p.s) && p.s[p.pos] == '}' {
				p.pos++
				return out, nil
			}
			kv, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			key, ok := kv.(string)
			if !ok {
				return nil, fmt.Errorf("dict key must be a string in eval")
			}
			p.skipWS()
			if p.pos >= len(p.s) || p.s[p.pos] != ':' {
				return nil, fmt.Errorf("expected ':' in eval dict")
			}
			p.pos++
			vv, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			out[key] = vv
			p.skipWS()
			if p.pos < len(p.s) && p.s[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.s) && p.s[p.pos] == '}' {
				p.pos++
				return out, nil
			}
			return nil, fmt.Errorf("expected ',' or '}' in eval dict")
		}
	case c == '\'' || c == '"':
		return p.parseString()
	case c == '-' || (c >= '0' && c <= '9'):
		return p.parseNumber()
	default:
		start := p.pos
		for p.pos < len(p.s) && (p.s[p.pos] == '_' || p.s[p.pos] == '.' ||
			(p.s[p.pos] >= 'a' && p.s[p.pos] <= 'z') || (p.s[p.pos] >= 'A' && p.s[p.pos] <= 'Z')) {
			p.pos++
		}
		ident := p.s[start:p.pos]
		if ident == "True" {
			return true, nil
		}
		if ident == "False" {
			return false, nil
		}
		if ident != "ref" {
			return nil, fmt.Errorf("unsupported name %q in eval (only ref(), True and False are allowed)", ident)
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != '(' {
			return nil, fmt.Errorf("expected '(' after ref in eval")
		}
		p.pos++
		sv, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		str, ok := sv.(string)
		if !ok {
			return nil, fmt.Errorf("ref() argument must be a string")
		}
		p.skipWS()
		if p.pos >= len(p.s) || p.s[p.pos] != ')' {
			return nil, fmt.Errorf("expected ')' after ref in eval")
		}
		p.pos++
		r, err := p.l.resolveRef(str)
		if err != nil {
			return nil, err
		}
		return evalRefID(strconv.Itoa(r.id)), nil
	}
}

func (p *evalParser) parseString() (any, error) {
	quote := p.s[p.pos]
	p.pos++
	var sb strings.Builder
	for p.pos < len(p.s) {
		c := p.s[p.pos]
		if c == '\\' && p.pos+1 < len(p.s) {
			p.pos++
			sb.WriteByte(p.s[p.pos])
			p.pos++
			continue
		}
		if c == quote {
			p.pos++
			return sb.String(), nil
		}
		sb.WriteByte(c)
		p.pos++
	}
	return nil, fmt.Errorf("unterminated string in eval")
}

func (p *evalParser) parseNumber() (any, error) {
	start := p.pos
	for p.pos < len(p.s) && (p.s[p.pos] == '-' || p.s[p.pos] == '.' ||
		(p.s[p.pos] >= '0' && p.s[p.pos] <= '9')) {
		p.pos++
	}
	text := p.s[start:p.pos]
	if strings.Contains(text, ".") {
		f, err := strconv.ParseFloat(text, 64)
		return f, err
	}
	n, err := strconv.Atoi(text)
	return n, err
}

// ---------------------------------------------------------------------
// CSV loader
// ---------------------------------------------------------------------

func (l *dataLoader) loadCSV(content []byte) error {
	r := csv.NewReader(bytes.NewReader(content))
	r.TrimLeadingSpace = true
	rows, err := r.ReadAll()
	if err != nil {
		return fmt.Errorf("parse csv: %w", err)
	}
	if len(rows) < 1 {
		return fmt.Errorf("empty csv data file")
	}
	header := rows[0]
	if len(header) == 0 || strings.TrimSpace(header[0]) != "id" {
		return fmt.Errorf("csv data file must start with an id column, got %v", header)
	}
	type col struct {
		field string
		isRef bool
	}
	cols := make([]col, len(header))
	for i, h := range header {
		h = strings.TrimSpace(h)
		c := col{field: h}
		if strings.HasSuffix(h, ":id") {
			c.field = strings.TrimSuffix(h, ":id")
			c.isRef = true
		} else if strings.HasSuffix(h, "/id") {
			c.field = strings.TrimSuffix(h, "/id")
			c.isRef = true
		}
		cols[i] = c
	}
	_ = cols

	// Odoo convention: the CSV filename is the model name
	// (ir.model.access.csv -> ir.model.access, res.lang.csv -> res.lang).
	// LoadDataFile passes the manifest-relative path; keep just the base.
	model := strings.TrimSuffix(pathBase(l.csvPath), ".csv")
	m := l.env.Reg.Models[model]
	if m == nil {
		return fmt.Errorf("csv data file %s: unknown model %q (filename must be the model name, Odoo convention)", l.csvPath, model)
	}

	for rowNum, row := range rows[1:] {
		if len(row) == 0 || (len(row) == 1 && strings.TrimSpace(row[0]) == "") {
			continue
		}
		if len(row) != len(header) {
			return fmt.Errorf("csv row %d: got %d fields, want %d", rowNum+2, len(row), len(header))
		}
		rawID := strings.TrimSpace(row[0])
		vals := Attrs{}
		for i, c := range cols {
			if i == 0 {
				continue
			}
			text := strings.TrimSpace(row[i])
			if text == "" {
				continue
			}
			fd := m.Fields[c.field]
			if fd == nil {
				return fmt.Errorf("csv row %d: %s has no field %q", rowNum+2, model, c.field)
			}
			if c.isRef {
				r, err := l.resolveRef(text)
				if err != nil {
					return fmt.Errorf("csv row %d field %s: %w", rowNum+2, c.field, err)
				}
				vals[c.field] = r.id
				continue
			}
			v, err := l.convertTextValue(fd, text, "")
			if err != nil {
				return fmt.Errorf("csv row %d field %s: %w", rowNum+2, c.field, err)
			}
			vals[c.field] = v
		}
		mod, name, ok := splitXMLID(rawID)
		if !ok {
			mod, name = l.module, rawID
		}
		id, err := l.upsertRecord(mod+"."+name, model, vals)
		if err != nil {
			return fmt.Errorf("csv row %d: %w", rowNum+2, err)
		}
		if rawID != "" {
			l.addRef(rawID, dataRef{model, id})
		}
	}
	return nil
}

func (l *dataLoader) upsertRecord(xmlid, model string, vals Attrs) (int, error) {
	return l.env.UpsertByXMLID(xmlid, model, vals)
}
