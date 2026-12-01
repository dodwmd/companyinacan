package people

// Web pages of the equipment register (specs/083-assets). Like every page, they call Service methods
// only; what the caller may see or do is decided there.

import "net/http"

type assetRow struct {
	ID, Name, Category, Tag, Serial, State, Holder, HolderID, Since, Until string
}

type assetsData struct {
	Mine       []assetRow
	Past       []assetRow
	HasPerson  bool
	Manage     bool
	Register   []assetRow
	Truncated  bool
	Categories []assetOption
}

type assetOption struct{ ID, Name string }

func (u *UI) personAssetRows(items []PersonAsset) []assetRow {
	out := make([]assetRow, 0, len(items))
	for _, p := range items {
		row := assetRow{ID: p.AssetID, Name: p.Name, Category: u.msg("asset.cat." + p.Category), Tag: p.Tag, Serial: p.Serial, Since: p.AssignedOn, Until: p.ReturnedOn}
		if p.Outcome != "" {
			row.State = u.msg("asset.outcome." + p.Outcome)
		}
		out = append(out, row)
	}
	return out
}

func (u *UI) assetRow(n *namer, x *Asset) assetRow {
	row := assetRow{ID: x.ID, Name: x.Name, Category: u.msg("asset.cat." + x.Category), Tag: x.Tag, Serial: x.Serial, State: u.msg("asset.state." + x.State), Since: x.AssignedOn}
	if x.State == AssetAssigned {
		if x.HolderID == "" {
			row.Holder = u.msg("asset.holder_erased")
		} else {
			row.HolderID, row.Holder = x.HolderID, n.name(x.HolderID)
		}
	}
	return row
}

// assets shows my own items and, to those who keep the register, the register.
func (u *UI) assets(c *uiCtx) error {
	d := assetsData{HasPerson: c.a.HasPerson, Manage: u.Svc.CanManageAssets(c.a)}
	if c.a.HasPerson {
		mine, err := u.Svc.AssetsOfPerson(c.r.Context(), c.a, c.a.PersonID)
		if err != nil {
			return err
		}
		d.Mine, d.Past = u.personAssetRows(mine.Held), u.personAssetRows(mine.Past)
	}
	if d.Manage {
		n := u.namer(c)
		var cursor int64
		for pg := 0; pg < maxDirScan; pg++ {
			items, next, err := u.Svc.ListAssets(c.r.Context(), c.a, cursor, assetPageSize)
			if err != nil {
				return err
			}
			for i := range items {
				d.Register = append(d.Register, u.assetRow(n, &items[i]))
			}
			if next == 0 {
				break
			}
			cursor = next
			d.Truncated = pg == maxDirScan-1
		}
		for _, id := range AssetCategories {
			d.Categories = append(d.Categories, assetOption{ID: id, Name: u.msg("asset.cat." + id)})
		}
	}
	u.render(c.w, c.r, c, http.StatusOK, "assets.html", "nav.assets", d)
	return nil
}

func (u *UI) assetCreate(c *uiCtx) error {
	x, err := u.Svc.CreateAsset(c.r.Context(), c.a, AssetInput{Category: c.form("category"), Name: c.form("name"), Tag: c.form("tag"), Serial: c.form("serial")})
	if err != nil {
		return err
	}
	return c.redirect(withOK("/assets/"+esc(x.ID), "saved"))
}

type assetDetail struct {
	Item         assetRow
	AssignmentID string
	Today        string
	Available    bool
	Assigned     bool
	Retired      string
	People       []assetOption
	Truncated    bool
	History      []assetRow
}

// assignable lists the people an item may be handed to, for the select box.
func (u *UI) assignable(c *uiCtx) (out []assetOption, truncated bool, err error) {
	var cursor int64
	for pg := 0; pg < maxDirScan; pg++ {
		items, next, err := u.Svc.ListPeople(c.r.Context(), c.a, PersonFilter{AfterSeq: cursor, Limit: dirPageSize})
		if err != nil {
			return nil, false, err
		}
		for i := range items {
			if p := &items[i]; p.Status != StCandidate && p.Status != StFormer {
				out = append(out, assetOption{ID: p.ID, Name: displayName(p)})
			}
		}
		if next == 0 {
			return out, false, nil
		}
		cursor = next
	}
	return out, true, nil
}

func (u *UI) asset(c *uiCtx) error {
	x, err := u.Svc.GetAsset(c.r.Context(), c.a, c.r.PathValue("id"))
	if err != nil {
		return err
	}
	n := u.namer(c)
	d := assetDetail{Item: u.assetRow(n, x), AssignmentID: x.AssignmentID, Today: u.Svc.today(),
		Available: x.State == AssetAvailable, Assigned: x.State == AssetAssigned, Retired: x.RetiredOn}
	if d.Available {
		if d.People, d.Truncated, err = u.assignable(c); err != nil {
			return err
		}
	}
	for _, h := range x.History {
		row := assetRow{Since: h.AssignedOn, Until: h.ReturnedOn, Holder: u.msg("asset.holder_erased")}
		if h.PersonID != "" {
			row.HolderID, row.Holder = h.PersonID, n.name(h.PersonID)
		}
		if h.Outcome != "" {
			row.State = u.msg("asset.outcome." + h.Outcome)
		}
		d.History = append(d.History, row)
	}
	u.render(c.w, c.r, c, http.StatusOK, "asset.html", "nav.assets", d)
	return nil
}

func (u *UI) assetAssign(c *uiCtx) error {
	id := c.r.PathValue("id")
	if _, err := u.Svc.AssignAsset(c.r.Context(), c.a, id, c.form("person_id"), c.form("date")); err != nil {
		return err
	}
	return c.redirect(withOK("/assets/"+esc(id), "saved"))
}

func (u *UI) assetReturn(c *uiCtx) error {
	id := c.r.PathValue("id")
	if _, err := u.Svc.ReturnAsset(c.r.Context(), c.a, id, c.form("assignment_id"), c.form("date")); err != nil {
		return err
	}
	return c.redirect(withOK("/assets/"+esc(id), "saved"))
}

func (u *UI) assetRetire(c *uiCtx) error {
	id := c.r.PathValue("id")
	// The box confirms that the item still assigned is not coming back; without it the service
	// refuses to retire an assigned item.
	var notReturned string
	if c.form("not_returned") != "" {
		notReturned = c.form("assignment_id")
	}
	if _, err := u.Svc.RetireAsset(c.r.Context(), c.a, id, notReturned, c.form("date")); err != nil {
		return err
	}
	return c.redirect(withOK("/assets/"+esc(id), "saved"))
}

type taskLine struct {
	Title, Due string
	Done       bool
}

type leaverRow struct {
	ID, Name, Status, State, EndDate string
	Held                             []assetRow
	Tasks                            []taskLine
}

type leaversData struct {
	Leavers   []leaverRow
	Unlinked  []assetRow
	Truncated bool
}

// assetLeavers shows what each leaver still holds beside their offboarding checklist.
func (u *UI) assetLeavers(c *uiCtx) error {
	rep, err := u.Svc.AssetLeavers(c.r.Context(), c.a)
	if err != nil {
		return err
	}
	n := u.namer(c)
	d := leaversData{Truncated: rep.Truncated}
	for _, l := range rep.Leavers {
		row := leaverRow{ID: l.PersonID, Name: n.name(l.PersonID), Status: u.statusLabel(l.Status), State: string(l.Status), EndDate: l.EndDate, Held: u.personAssetRows(l.Held)}
		for _, t := range l.Tasks {
			row.Tasks = append(row.Tasks, taskLine{Title: t.Title, Due: t.DueDate, Done: t.Done})
		}
		d.Leavers = append(d.Leavers, row)
	}
	for i := range rep.Unlinked {
		d.Unlinked = append(d.Unlinked, u.assetRow(n, &rep.Unlinked[i]))
	}
	u.render(c.w, c.r, c, http.StatusOK, "asset_leavers.html", "asset.leavers", d)
	return nil
}
