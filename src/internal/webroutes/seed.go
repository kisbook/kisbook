package webroutes

import (
	"fmt"
	"strings"

	"kisbook/internal/orm"
)

// registerSeedXMLID binds a Go-seeded metadata record to a stable
// xmlid (F2) so external references and import/export resolve it
// across boots. No-op when ir.model.data is not registered.
func registerSeedXMLID(env *orm.Env, xmlid, model string, id int) error {
	if env.Reg.Models[orm.XMLIDModel] == nil || id == 0 {
		return nil
	}
	mod, name, ok := strings.Cut(xmlid, ".")
	if !ok {
		return fmt.Errorf("seed xmlid %q: want module.name", xmlid)
	}
	if err := env.RegisterXMLID(mod, name, model, id); err != nil {
		return fmt.Errorf("register seed xmlid %s: %w", xmlid, err)
	}
	return nil
}

// SeedMetadata installs framework metadata records (module registry rows,
// a Users action/menu, res.users list/form views) on first boot. It is
// idempotent: existing records are never duplicated or reset. Seeded
// records get stable xmlids under the "base" module (F2).
func SeedMetadata(env *orm.Env, loadedModules []string) error {
	for _, name := range loadedModules {
		var modID int
		if ids := env.Store.Search("ir.module.module", "name", name); len(ids) > 0 {
			modID = ids[0]
		} else {
			var err error
			modID, err = env.Create("ir.module.module", orm.Attrs{
				"name": name, "state": "installed",
			})
			if err != nil {
				return fmt.Errorf("seed module %s: %w", name, err)
			}
		}
		if err := registerSeedXMLID(env, "base.module_"+name, "ir.module.module", modID); err != nil {
			return err
		}
	}

	// Users action (act_window on res.users).
	actionID := 0
	if ids := env.Store.Search("ir.actions.act_window", "res_model", "res.users"); len(ids) > 0 {
		actionID = ids[0]
	} else {
		var err error
		actionID, err = env.Create("ir.actions.act_window", orm.Attrs{
			"name": "Users", "res_model": "res.users", "view_mode": "list,form",
		})
		if err != nil {
			return fmt.Errorf("seed users action: %w", err)
		}
	}
	if err := registerSeedXMLID(env, "base.action_res_users", "ir.actions.act_window", actionID); err != nil {
		return err
	}

	// Settings app menu + Users child menu (find-or-create each, so
	// pre-existing databases missing the child still gain it).
	settingsID := 0
	if ids := env.Store.Search("ir.ui.menu", "name", "Settings"); len(ids) > 0 {
		settingsID = ids[0]
	} else {
		var err error
		settingsID, err = env.Create("ir.ui.menu", orm.Attrs{
			"name": "Settings", "sequence": 10,
		})
		if err != nil {
			return fmt.Errorf("seed settings menu: %w", err)
		}
	}
	if err := registerSeedXMLID(env, "base.menu_settings", "ir.ui.menu", settingsID); err != nil {
		return err
	}
	usersMenuID := 0
	for _, mid := range env.Store.Search("ir.ui.menu", "name", "Users") {
		if rec, ok := env.Store.Get("ir.ui.menu", mid); ok {
			if pid, _ := orm.ToInt(rec["parent_id"]); pid == settingsID {
				usersMenuID = mid
				break
			}
		}
	}
	if usersMenuID == 0 {
		var err error
		usersMenuID, err = env.Create("ir.ui.menu", orm.Attrs{
			"name": "Users", "parent_id": settingsID, "sequence": 10,
			"action": fmt.Sprintf("ir.actions.act_window,%d", actionID),
		})
		if err != nil {
			return fmt.Errorf("seed users menu: %w", err)
		}
	}
	if err := registerSeedXMLID(env, "base.menu_users", "ir.ui.menu", usersMenuID); err != nil {
		return err
	}

	// System views, upserted by name: databases created before a view
	// existed (or before its arch changed) pick up the current arch on
	// next boot. The preferences arch mirrors Python's
	// view_users_form_simple_modif (header, Preferences/Calendar/
	// Security notebook pages, Update Preferences footer), limited to
	// fields and buttons Kisbook implements: the API-keys and devices
	// sections of Python's Security page are omitted (their models do
	// not exist yet), as is the "add a language" action button.
	prefsArch := `<form string="My Preferences" edit="1"><sheet>` +
		`<widget name="notification_alert"/>` +
		`<div class="d-flex align-items-center"><div>` +
		`<field name="image_1920" widget="contact_image" options="{'preview_image': 'avatar_128'}"/>` +
		`<field name="avatar_128" invisible="1"/>` +
		`</div><div class="oe_title flex-fill ms-2">` +
		`<h1 class="d-flex align-items-center"><field name="name"/></h1>` +
		`<h5 class="d-flex align-items-baseline mb-0"><i class="fa fa-fw fa-envelope text-primary" title="Email"/><field name="email" placeholder="Email" class="w-75"/></h5>` +
		`<h5 class="d-flex align-items-baseline mb-0"><i class="fa fa-fw fa-phone text-primary" title="Phone"/><field name="phone" placeholder="Phone" class="w-75"/></h5>` +
		`</div></div>` +
		`<notebook>` +
		`<page string="Preferences" name="preferences_page"><group><group>` +
		`<label for="lang"/><field name="lang" required="1"/>` +
		`<field name="signature"/>` +
		`</group><group name="other_preferences"/></group></page>` +
		`<page name="calendar" string="Calendar"><group><group name="calendar_preferences">` +
		`<field name="tz" widget="timezone_mismatch" options="{'tz_offset_field': 'tz_offset'}"/>` +
		`<field name="tz_offset" invisible="1"/>` +
		`</group><group name="other_calendar_preferences"/></group></page>` +
		`<page string="Security" name="page_security">` +
		`<div name="auth" class="d-flex"><div class="col-7 col-sm-6 col-lg-3 d-flex flex-column"><span class="o_form_label">Change Password</span><span class="text-muted">Update if compromised.</span></div>` +
		`<button name="preference_change_password" type="object" string="Change password" class="btn btn-secondary h-100 my-auto"/></div>` +
		`</page></notebook>` +
		`<footer><button name="preference_save" type="object" string="Update Preferences" class="btn-primary" data-hotkey="q"/>` +
		`<button name="preference_cancel" string="Discard" special="cancel" data-hotkey="x" class="btn-secondary"/></footer>` +
		`</sheet></form>`
	views := []struct {
		name     string
		xmlid    string
		model    string
		arch     string
		priority int
	}{
		{"res.users.list", "base.view_users_tree", "res.users", `<list string="Users"><field name="login"/><field name="name"/><field name="active"/><field name="company_id"/></list>`, 16},
		{"res.users.form", "base.view_users_form", "res.users", `<form string="User"><field name="login"/><field name="name"/><field name="lang"/><field name="company_id"/><field name="active"/></form>`, 16},
		{"res.users.preferences.form", "base.view_users_form_simple_modif", "res.users", prefsArch, 18},
		{"change.password.own.form", "base.view_change_password_own_form", "change.password.own", `<form string="Change Password"><group><field name="new_password" password="True" required="1"/><field name="confirm_password" password="True" required="1"/></group><footer><button name="change_password" type="object" string="Change Password" class="btn-primary" data-hotkey="q"/><button special="cancel" string="Cancel" class="btn-secondary" data-hotkey="x"/></footer></form>`, 16},
	}
	for _, v := range views {
		var viewID int
		if ids := env.Store.Search("ir.ui.view", "name", v.name); len(ids) > 0 {
			viewID = ids[0]
			rec, _ := env.Store.Get("ir.ui.view", viewID)
			if rec["arch_base"] != v.arch {
				if err := env.Write("ir.ui.view", []int{viewID}, orm.Attrs{
					"arch_base": v.arch, "priority": v.priority, "model": v.model,
				}); err != nil {
					return fmt.Errorf("seed view %s: %w", v.name, err)
				}
			}
		} else {
			var err error
			viewID, err = env.Create("ir.ui.view", orm.Attrs{
				"name": v.name, "model": v.model, "arch_base": v.arch, "priority": v.priority,
			})
			if err != nil {
				return fmt.Errorf("seed view %s: %w", v.name, err)
			}
		}
		if err := registerSeedXMLID(env, v.xmlid, "ir.ui.view", viewID); err != nil {
			return err
		}
	}

	// Backfill computed tz_offset on users created before the field
	// existed (rewriting tz queues the recompute).
	for _, id := range env.AllIDs("res.users") {
		if v := env.Read("res.users", id, "tz_offset"); v == nil || v == false {
			if err := env.Write("res.users", []int{id}, orm.Attrs{
				"tz": env.Read("res.users", id, "tz"),
			}); err != nil {
				return fmt.Errorf("backfill tz_offset for user %d: %w", id, err)
			}
		}
	}
	if err := env.Flush(); err != nil {
		return fmt.Errorf("backfill tz_offset: %w", err)
	}
	return nil
}
