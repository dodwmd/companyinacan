package equity

// The leaver pages (specs/080-equity-leavers): who is leaving or has left, what would vest and lapse
// at the leaving date, and the confirmation of a termination, one grant at a time. Every refusal and
// every figure is the Service's.

import (
	"net/url"
	"strconv"
)

type leaverLine struct {
	Leaver
	Holder string
}

type leaversData struct {
	Items                []leaverLine
	Dismissed, Truncated bool
}

type leaverData struct {
	Leaver Leaver
	Holder string
	Date   string // the date the figures are for, as asked
	// Confirm is the grant whose termination is being confirmed, if one was chosen and can be.
	Confirm *LeaverGrant
}

// holderOf names each leaver by the first holder record of theirs.
func (u *UI) holdersOfLeavers(c *uiCtx, ls []Leaver) (map[string]string, error) {
	var ids []string
	for _, l := range ls {
		for _, g := range l.Grants {
			ids = append(ids, g.StakeholderID)
		}
	}
	names, err := u.holderNames(c, ids)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range ls {
		for _, g := range l.Grants {
			if out[l.PartyID] == "" {
				out[l.PartyID] = names[g.StakeholderID]
			}
		}
	}
	return out, nil
}

func (u *UI) leavers(c *uiCtx) error {
	dismissed := c.query("dismissed") == "yes"
	list, err := u.Svc.Leavers(c.ctx(), c.a, dismissed)
	if err != nil {
		return err
	}
	names, err := u.holdersOfLeavers(c, list.Items)
	if err != nil {
		return err
	}
	d := leaversData{Dismissed: dismissed, Truncated: list.Truncated}
	for _, l := range list.Items {
		d.Items = append(d.Items, leaverLine{l, names[l.PartyID]})
	}
	return u.view(c, "leavers.html", "leaver.list_title", d)
}

func (u *UI) leaver(c *uiCtx) error {
	l, err := u.Svc.Leaver(c.ctx(), c.a, c.id(), c.query("on"))
	if err != nil {
		return err
	}
	names, err := u.holdersOfLeavers(c, []Leaver{*l})
	if err != nil {
		return err
	}
	d := leaverData{Leaver: *l, Holder: names[l.PartyID], Date: c.query("on")}
	if d.Date == "" {
		d.Date = l.LeavingOn
	}
	for i, g := range l.Grants {
		if g.GrantID == c.query("grant") && g.Action == LeaverTerminate && !g.OtherPersonNeeded && !l.Dismissed {
			d.Confirm = &l.Grants[i]
		}
	}
	return u.view(c, "leaver.html", "leaver.title", d)
}

func (c *uiCtx) revision() int64 {
	n, _ := strconv.ParseInt(c.form("revision"), 10, 64)
	return n
}

// leaverTerminate cannot be undone: it is confirmed by a step-up.
func (u *UI) leaverTerminate(c *uiCtx) error {
	a, err := u.stepUp(c)
	if err != nil {
		return err
	}
	party := c.id()
	if _, err := u.Svc.ConfirmLeaverTermination(c.ctx(), a, party, c.r.PathValue("grant"), c.form("termination_date"), c.form("for_cause") == "yes", c.revision(), c.form("grant_revision")); err != nil {
		return err
	}
	c.done("/company/leavers/"+url.PathEscape(party), "flash.leaver_terminated")
	return nil
}

func (u *UI) leaverDismiss(c *uiCtx) error {
	if err := u.Svc.DismissLeaver(c.ctx(), c.a, c.id(), c.revision(), false); err != nil {
		return err
	}
	c.done("/company/leavers", "flash.leaver_dismissed")
	return nil
}

func (u *UI) leaverReopen(c *uiCtx) error {
	if err := u.Svc.DismissLeaver(c.ctx(), c.a, c.id(), c.revision(), true); err != nil {
		return err
	}
	c.done("/company/leavers", "flash.leaver_reopened")
	return nil
}
