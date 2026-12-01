package board

// Pages of the entity module: legal entities, contacts, documents, share class links, statutory
// registers and the filings calendar.

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

type entitiesData struct {
	List []*LegalEntity
	Caps SectionCaps
}

func (u *UI) entities(c *uiCtx) error {
	l, err := u.Svc.ListLegalEntities(c.ctx(), c.a)
	if err != nil {
		return err
	}
	return u.view(c, "entities.html", "entities.title", entitiesData{List: l, Caps: u.Svc.Capabilities(c.a)})
}

func (u *UI) entityCreate(c *uiCtx) error {
	e, err := u.Svc.CreateLegalEntity(c.ctx(), c.a, LegalEntityInput{Name: c.form("name"), Jurisdiction: c.form("jurisdiction"), EntityType: c.form("entity_type"),
		IncorporatedOn: c.form("incorporated_on"), FiscalYearEnd: c.form("fiscal_year_end"), RegNumber: c.form("registration_number"), TaxID: c.form("tax_id"),
		EquityEntityRef: c.form("equity_entity_ref")})
	if err != nil {
		return err
	}
	return c.done("/entities/"+e.ID, "flash.entity_created")
}

type entityData struct {
	Entity    *LegalEntity
	Caps      EntityCaps
	Contacts  []Contact
	Documents []Document
	Classes   []ShareClassLink
}

func (u *UI) entityPage(c *uiCtx) error {
	d := entityData{}
	var err error
	if d.Entity, err = u.Svc.GetLegalEntity(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps, err = u.Svc.EntityCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Contacts, err = u.Svc.ListContacts(c.ctx(), c.a, c.id(), "all"); err != nil {
		return err
	}
	if d.Documents, err = u.Svc.ListDocuments(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Classes, err = u.Svc.ListShareClassLinks(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	return u.view(c, "entity.html", "entity.title", d)
}

type identifiersData struct {
	Entity *LegalEntity
	IDs    *Identifiers
}

// identifiers is a page of its own so the audited read happens only when somebody asks for it.
func (u *UI) identifiers(c *uiCtx) error {
	e, err := u.Svc.GetLegalEntity(c.ctx(), c.a, c.id())
	if err != nil {
		return err
	}
	i, err := u.Svc.GetIdentifiers(c.ctx(), c.a, c.id())
	if err != nil {
		return err
	}
	return u.view(c, "identifiers.html", "ids.title", identifiersData{e, i})
}

func (u *UI) entityStatus(c *uiCtx) error {
	a := c.a
	if c.form("status") == "dissolved" { // final
		var err error
		if a, err = u.stepUp(c); err != nil {
			return err
		}
	}
	e, err := u.Svc.SetEntityStatus(c.ctx(), a, c.id(), c.form("status"))
	if err != nil {
		return err
	}
	return c.done("/entities/"+e.ID, "flash.status")
}

func (u *UI) contactAdd(c *uiCtx) error {
	if _, err := u.Svc.AddContact(c.ctx(), c.a, c.id(), ContactInput{Kind: c.form("kind"), Name: c.form("name"), Address: c.form("address"),
		PersonRef: c.form("person_ref"), EffectiveFrom: c.form("effective_from")}); err != nil {
		return err
	}
	return c.done("/entities/"+c.id(), "flash.contact")
}

func (u *UI) documentAdd(c *uiCtx) error {
	if _, err := u.Svc.AddDocument(c.ctx(), c.a, c.id(), DocumentInput{Kind: c.form("kind"), DocRef: c.form("doc_ref"), Title: c.form("title")}); err != nil {
		return err
	}
	return c.done("/entities/"+c.id(), "flash.document")
}

func (u *UI) shareClassAdd(c *uiCtx) error {
	if _, err := u.Svc.LinkShareClass(c.ctx(), c.a, c.id(), c.form("class_ref")); err != nil {
		return err
	}
	return c.done("/entities/"+c.id(), "flash.share_class")
}

// ---- statutory registers -------------------------------------------------------------------

type registerData struct {
	Unlinked              bool // the sign-in names no person, as no can-core one does
	Entity                *LegalEntity
	Caps                  EntityCaps
	View                  *RegisterView
	Kinds                 []string
	Today                 string
	Unattested            []Entry
	Correctable           []Entry
	Directors, Members    bool
	Charges, KnownAtGiven bool
}

func (u *UI) register(c *uiCtx) error {
	d := registerData{Today: u.Svc.today(), Unlinked: c.a.PersonID == ""}
	var err error
	if d.Entity, err = u.Svc.GetLegalEntity(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps, err = u.Svc.EntityCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	reg := c.r.PathValue("register")
	if d.View, err = u.Svc.ViewRegister(c.ctx(), c.a, c.id(), reg, c.query("as_of"), c.query("known_at"), true); err != nil {
		return err
	}
	d.Kinds = registerKinds[d.View.Register]
	d.Directors, d.Members, d.Charges = d.View.Register == RegDirectors, d.View.Register == RegMembers, d.View.Register == RegCharges
	d.KnownAtGiven = d.View.KnownAt != ""
	corrected := map[string]bool{}
	for _, e := range d.View.Entries {
		if e.CorrectsID != "" {
			corrected[e.CorrectsID] = true
		}
	}
	for _, e := range d.View.Entries {
		if !e.Attested {
			d.Unattested = append(d.Unattested, e)
		}
		if !corrected[e.ID] {
			d.Correctable = append(d.Correctable, e)
		}
	}
	return u.view(c, "register.html", "register.title", d)
}

func (u *UI) registerRecord(c *uiCtx) error {
	a, err := u.stepUp(c) // a register entry is never edited or removed
	if err != nil {
		return err
	}
	qty, err := c.number("quantity")
	if err != nil {
		return err
	}
	detail := map[string]string{}
	for _, k := range []string{"name", "address", "date_of_birth", "email", "description"} {
		if v := c.form("detail_" + k); v != "" {
			detail[k] = v
		}
	}
	e, err := u.Svc.RecordEntry(c.ctx(), a, c.id(), c.r.PathValue("register"), EntryInput{Kind: c.form("kind"), PartyRef: c.form("party_ref"), Office: c.form("office"),
		Title: c.form("title"), ClassRef: c.form("class_ref"), Quantity: qty, EffectiveOn: c.form("effective_on"), Detail: detail,
		ResolutionRef: c.form("resolution_ref"), CorrectsID: c.form("corrects_id")})
	if err != nil {
		return err
	}
	return c.done("/entities/"+c.id()+"/registers/"+registerName(e.Register), "flash.entry")
}

func (u *UI) registerAttest(c *uiCtx) error {
	a, err := u.stepUp(c)
	if err != nil {
		return err
	}
	ent, err := u.Svc.GetLegalEntity(c.ctx(), a, c.id())
	if err != nil {
		return err
	}
	e, err := u.Svc.AttestEntry(c.ctx(), a, c.form("entry_id"))
	if err != nil {
		return err
	}
	return c.done("/entities/"+ent.ID+"/registers/"+registerName(e.Register), "flash.attested")
}

// ---- filings calendar ----------------------------------------------------------------------

type filingRow struct {
	Entity string
	Filing Filing
}

type filingsData struct {
	Rows    []filingRow
	Overdue int
}

// filings is every pending due date of the entities the caller can see, soonest first. The business
// overview of can-core links here.
func (u *UI) filings(c *uiCtx) error {
	ents, err := u.Svc.ListLegalEntities(c.ctx(), c.a)
	if err != nil {
		return err
	}
	var d filingsData
	for _, e := range ents {
		caps, err := u.Svc.EntityCapabilities(c.ctx(), c.a, e.ID)
		if err != nil {
			return err
		}
		if !caps.Registers {
			continue
		}
		l, err := u.Svc.ListFilings(c.ctx(), c.a, e.ID, "pending")
		if err != nil {
			return err
		}
		for _, f := range l {
			d.Rows = append(d.Rows, filingRow{Entity: e.Name, Filing: f})
			if f.Overdue {
				d.Overdue++
			}
		}
	}
	sort.SliceStable(d.Rows, func(i, j int) bool { return d.Rows[i].Filing.DueOn < d.Rows[j].Filing.DueOn })
	return u.view(c, "filings.html", "filings.title", d)
}

type entityFilingsData struct {
	Entity *LegalEntity
	Caps   EntityCaps
	Status string
	List   []Filing
	Today  string
}

func (u *UI) entityFilings(c *uiCtx) error {
	d := entityFilingsData{Status: c.query("status"), Today: u.Svc.today()}
	var err error
	if d.Entity, err = u.Svc.GetLegalEntity(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps, err = u.Svc.EntityCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.List, err = u.Svc.ListFilings(c.ctx(), c.a, c.id(), d.Status); err != nil {
		return err
	}
	return u.view(c, "entityfilings.html", "filings.title", d)
}

func (u *UI) obligationAdd(c *uiCtx) error {
	var leads []int
	if v := c.form("lead_days"); v != "" {
		for _, p := range strings.Split(v, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(p))
			if err != nil {
				return invalid("reminder days are whole numbers separated by commas")
			}
			leads = append(leads, n)
		}
	}
	if _, err := u.Svc.CreateObligation(c.ctx(), c.a, c.id(), ObligationInput{Name: c.form("name"), Authority: c.form("authority"),
		FirstDueOn: c.form("first_due_on"), Recurrence: c.form("recurrence"), LeadDays: leads}); err != nil {
		return err
	}
	return c.done("/entities/"+c.id()+"/filings", "flash.obligation")
}

type filingData struct {
	Entity *LegalEntity
	Caps   EntityCaps
	Filing Filing
	Today  string
}

// findFiling is one due date of one entity, as the caller may list it.
func (u *UI) findFiling(c *uiCtx, entityID, filingID string) (Filing, error) {
	l, err := u.Svc.ListFilings(c.ctx(), c.a, entityID, "")
	if err != nil {
		return Filing{}, err
	}
	i := slices.IndexFunc(l, func(f Filing) bool { return f.ID == filingID })
	if i < 0 {
		return Filing{}, ErrNotFound
	}
	return l[i], nil
}

func (u *UI) filingPage(c *uiCtx) error {
	d := filingData{Today: u.Svc.today()}
	var err error
	if d.Entity, err = u.Svc.GetLegalEntity(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps, err = u.Svc.EntityCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Filing, err = u.findFiling(c, c.id(), c.sub()); err != nil {
		return err
	}
	return u.view(c, "filing.html", "filing.title", d)
}

func (u *UI) filingMark(c *uiCtx) error {
	a, err := u.stepUp(c) // a recorded filing is immutable
	if err != nil {
		return err
	}
	if _, err := u.findFiling(c, c.id(), c.sub()); err != nil {
		return err
	}
	if _, err := u.Svc.MarkFiling(c.ctx(), a, c.sub(), FilingResult{Status: c.form("status"), FiledOn: c.form("filed_on"), DocRef: c.form("doc_ref")}); err != nil {
		return err
	}
	return c.done("/entities/"+c.id()+"/filings", "flash.filing")
}
