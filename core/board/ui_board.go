package board

// Pages of the board module: bodies and members, meetings, minutes, action items and resolutions.

import (
	"encoding/json"
	"strings"
)

// uiTitles bounds how many resolutions of a body are opened to show their titles: each one is an
// audited read of the text.
const uiTitles = 30

type bodiesData struct {
	List []*Body
	Caps SectionCaps
}

func (u *UI) bodies(c *uiCtx) error {
	l, err := u.Svc.ListBodies(c.ctx(), c.a)
	if err != nil {
		return err
	}
	return u.view(c, "bodies.html", "bodies.title", bodiesData{l, u.Svc.Capabilities(c.a)})
}

func (u *UI) bodyCreate(c *uiCtx) error {
	var n [6]int
	for i, f := range []string{"notice_days", "quorum_num", "quorum_den", "pass_num", "pass_den", "quorum_min"} {
		v, err := c.count(f)
		if err != nil {
			return err
		}
		n[i] = v
	}
	excl := c.form("quorum_excludes_recused") == "yes"
	b, err := u.Svc.CreateBody(c.ctx(), c.a, BodyInput{Name: c.form("name"), Kind: c.form("kind"), EntityRef: c.form("entity_ref"), NoticeDays: n[0],
		QuorumNum: n[1], QuorumDen: n[2], QuorumMin: n[5], QuorumExcludesRecused: &excl, PassNum: n[3], PassDen: n[4],
		PassInclusive: c.form("pass_inclusive") == "yes", NoticeBasis: c.form("notice_basis")})
	if err != nil {
		return err
	}
	return c.done("/bodies/"+b.ID, "flash.body_created")
}

type bodyData struct {
	Body        *Body
	Caps        BodyCaps
	Members     []Member
	Open        []Member // terms that can still be ended
	Meetings    []*Meeting
	Resolutions []*Resolution
	Today, Idem string
}

func (u *UI) bodyPage(c *uiCtx) error {
	d := bodyData{Today: u.Svc.today(), Idem: newRequestID()}
	var err error
	if d.Body, err = u.Svc.GetBody(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps, err = u.Svc.BodyCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Members, err = u.Svc.ListMembers(c.ctx(), c.a, c.id(), "all"); err != nil {
		return err
	}
	for _, m := range d.Members {
		if m.EndDate == "" {
			d.Open = append(d.Open, m)
		}
	}
	if d.Meetings, err = u.Svc.ListMeetings(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps.Resolutions {
		if d.Resolutions, err = u.resolutionsWithTitles(c, c.id(), ""); err != nil {
			return err
		}
	}
	return u.view(c, "body.html", "body.title", d)
}

// resolutionsWithTitles lists a body's resolutions (of one meeting when given) and opens the newest
// to show their titles, as far as the caller may read them.
func (u *UI) resolutionsWithTitles(c *uiCtx, bodyID, meetingID string) ([]*Resolution, error) {
	l, err := u.Svc.ListResolutions(c.ctx(), c.a, bodyID)
	if err != nil {
		return nil, err
	}
	var out []*Resolution
	for _, r := range l {
		if meetingID != "" && r.MeetingID != meetingID {
			continue
		}
		if len(out) < uiTitles {
			if r, err = u.Svc.GetResolution(c.ctx(), c.a, r.ID); err != nil {
				return nil, err
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func (u *UI) memberAdd(c *uiCtx) error {
	if _, err := u.Svc.AddMember(c.ctx(), c.a, c.id(), MemberInput{PersonID: c.form("person_id"), Role: c.form("role"), StartDate: c.form("start_date")}); err != nil {
		return err
	}
	return c.done("/bodies/"+c.id(), "flash.member")
}

func (u *UI) memberEnd(c *uiCtx) error {
	if err := c.confirmed(); err != nil {
		return err
	}
	if _, err := u.Svc.EndMember(c.ctx(), c.a, c.id(), c.form("member_id"), c.form("end_date")); err != nil {
		return err
	}
	return c.done("/bodies/"+c.id(), "flash.member_ended")
}

func (u *UI) meetingSchedule(c *uiCtx) error {
	var invitees []Invitee
	for _, line := range strings.Split(c.form("invitees"), "\n") {
		f := strings.Fields(line)
		switch len(f) {
		case 0:
		case 1:
			invitees = append(invitees, Invitee{PersonID: f[0], Capacity: "attendee"})
		case 2:
			invitees = append(invitees, Invitee{PersonID: f[0], Capacity: f[1]})
		default:
			return invalid("write one invitee per line: person id, then attendee or officer")
		}
	}
	m, err := u.Svc.ScheduleMeeting(c.ctx(), c.a, c.id(), MeetingInput{Title: c.form("title"), StartsOn: c.form("starts_on"), StartsTime: c.form("starts_time"),
		Mode: c.form("mode"), NoticeGivenOn: c.form("notice_given_on"), WaiverRef: c.form("short_notice_waiver_ref"), Invitees: invitees})
	if err != nil {
		return err
	}
	return c.done("/meetings/"+m.ID, "flash.meeting")
}

// ---- meetings ------------------------------------------------------------------------------

type meetingData struct {
	Meeting     *Meeting
	Body        *Body
	Caps        MeetingCaps
	BodyCaps    BodyCaps
	Members     []Member
	Agenda      []AgendaItem
	Attendance  []Attendee
	Quorum      *QuorumResult
	Pack        *Pack
	Resolutions []*Resolution
	Minutes     []Minutes
	Actions     []*ActionItem
	Today       string
	Scheduled   bool
	HasDraft    bool
	Started     bool
}

func (u *UI) meetingPage(c *uiCtx) error {
	d := meetingData{Today: u.Svc.today()}
	var err error
	if d.Meeting, err = u.Svc.GetMeeting(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	d.Scheduled, d.Started = d.Meeting.Status == "scheduled", d.Meeting.StartsOn <= d.Today
	if d.Caps, err = u.Svc.MeetingCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	bodyID := d.Meeting.BodyID
	if d.Body, err = u.Svc.GetBody(c.ctx(), c.a, bodyID); err != nil {
		return err
	}
	if d.BodyCaps, err = u.Svc.BodyCapabilities(c.ctx(), c.a, bodyID); err != nil {
		return err
	}
	if d.Members, err = u.Svc.ListMembers(c.ctx(), c.a, bodyID, d.Meeting.StartsOn); err != nil {
		return err
	}
	if d.Agenda, err = u.Svc.ListAgenda(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Caps.Attendance {
		if d.Attendance, err = u.Svc.ListAttendance(c.ctx(), c.a, c.id()); err != nil {
			return err
		}
	}
	if d.Caps.Quorum {
		if d.Quorum, err = u.Svc.Quorum(c.ctx(), c.a, c.id()); err != nil {
			return err
		}
	}
	if d.Caps.Pack {
		if d.Pack, err = u.Svc.GetPack(c.ctx(), c.a, c.id()); err != nil {
			return err
		}
	}
	if d.BodyCaps.Resolutions {
		if d.Resolutions, err = u.resolutionsWithTitles(c, bodyID, c.id()); err != nil {
			return err
		}
	}
	if d.Minutes, err = u.Svc.ListMinutes(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	for _, m := range d.Minutes {
		d.HasDraft = d.HasDraft || m.Status == "draft"
	}
	if d.Actions, err = u.Svc.ListActions(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	return u.view(c, "meeting.html", "meeting.title", d)
}

func (u *UI) meetingStatus(c *uiCtx) error {
	if c.form("status") == "cancelled" {
		if err := c.confirmed(); err != nil {
			return err
		}
	}
	if _, err := u.Svc.SetMeetingStatus(c.ctx(), c.a, c.id(), c.form("status")); err != nil {
		return err
	}
	return c.done("/meetings/"+c.id(), "flash.status")
}

func (u *UI) agendaAdd(c *uiCtx) error {
	if _, err := u.Svc.AddAgendaItem(c.ctx(), c.a, c.id(), AgendaInput{Title: c.form("title"), Kind: c.form("kind"), ResolutionID: c.form("resolution_id")}); err != nil {
		return err
	}
	return c.done("/meetings/"+c.id(), "flash.agenda")
}

func (u *UI) attendanceRecord(c *uiCtx) error {
	if _, err := u.Svc.RecordAttendance(c.ctx(), c.a, c.id(), c.form("person_id"), c.form("status")); err != nil {
		return err
	}
	return c.done("/meetings/"+c.id(), "flash.attendance")
}

func (u *UI) packAdd(c *uiCtx) error {
	size, err := c.number("size_bytes")
	if err != nil {
		return err
	}
	if _, err := u.Svc.AddPackItem(c.ctx(), c.a, c.id(), PackInput{DocRef: c.form("doc_ref"), Title: c.form("title"), Note: c.form("note"), SizeBytes: size, SHA256: c.form("sha256")}); err != nil {
		return err
	}
	return c.done("/meetings/"+c.id(), "flash.pack")
}

func (u *UI) packIssue(c *uiCtx) error {
	if _, err := u.Svc.IssuePack(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	return c.done("/meetings/"+c.id(), "flash.pack_issued")
}

// ---- minutes -------------------------------------------------------------------------------

func (u *UI) minutesDraft(c *uiCtx) error {
	m, err := u.Svc.DraftMinutes(c.ctx(), c.a, c.id(), c.form("content"))
	if err != nil {
		return err
	}
	return c.done("/minutes/"+m.ID, "flash.minutes")
}

type minutesData struct {
	Unlinked bool // the sign-in names no person, as no can-core one does
	Minutes  *Minutes
	Meeting  *Meeting
	Caps     MinutesCaps
	// Shown identifies the text on the page, so an approval is of what was read.
	Shown string
}

func (u *UI) minutesPage(c *uiCtx) error {
	d := minutesData{Unlinked: c.a.PersonID == ""}
	var err error
	if d.Minutes, err = u.Svc.GetMinutes(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Meeting, err = u.Svc.GetMeeting(c.ctx(), c.a, d.Minutes.MeetingID); err != nil {
		return err
	}
	if d.Caps, err = u.Svc.MinutesCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	d.Shown = contentHash(d.Minutes.ID, d.Minutes.Content)
	return u.view(c, "minutes.html", "minutes.title", d)
}

func (u *UI) minutesEdit(c *uiCtx) error {
	m, err := u.Svc.EditMinutes(c.ctx(), c.a, c.id(), c.form("content"))
	if err != nil {
		return err
	}
	return c.done("/minutes/"+m.ID, "flash.minutes")
}

func (u *UI) minutesApprove(c *uiCtx) error {
	a, err := u.stepUp(c) // approved minutes never change
	if err != nil {
		return err
	}
	// The page showed one text: an edit made since then must be read before it is approved.
	shown, err := u.Svc.GetMinutes(c.ctx(), a, c.id())
	if err != nil {
		return err
	}
	if c.form("shown") != contentHash(shown.ID, shown.Content) {
		return conflict("the minutes changed since you read them: reload the page and read them again")
	}
	m, err := u.Svc.ApproveMinutes(c.ctx(), a, c.id())
	if err != nil {
		return err
	}
	return c.done("/minutes/"+m.ID, "flash.minutes_approved")
}

// ---- action items --------------------------------------------------------------------------

func (u *UI) actionAdd(c *uiCtx) error {
	if _, err := u.Svc.CreateAction(c.ctx(), c.a, c.id(), ActionInput{Text: c.form("text"), AssigneeID: c.form("assignee_person_id"), DueOn: c.form("due_on"),
		WorkIssueRef: c.form("work_issue_ref")}); err != nil {
		return err
	}
	return c.done("/meetings/"+c.id(), "flash.action")
}

type actionsData struct {
	List     []*ActionItem
	Unlinked bool
}

func (u *UI) myActions(c *uiCtx) error {
	l, err := u.Svc.ListActions(c.ctx(), c.a, "")
	if err != nil {
		return err
	}
	return u.view(c, "actions.html", "actions.title", actionsData{l, c.a.PersonID == ""})
}

func (u *UI) actionUpdate(c *uiCtx) error {
	it, err := u.Svc.UpdateAction(c.ctx(), c.a, c.id(), c.form("status"))
	if err != nil {
		return err
	}
	if c.form("from") == "meeting" {
		return c.done("/meetings/"+it.MeetingID, "flash.action")
	}
	return c.done("/actions", "flash.action")
}

// ---- resolutions ---------------------------------------------------------------------------

func (u *UI) resolutionCreate(c *uiCtx) error {
	in := ResolutionInput{MeetingID: c.form("meeting_id"), Kind: c.form("kind"), SecretBallot: c.form("secret_ballot") == "yes", Title: c.form("title"),
		Text: c.form("text"), Subjects: strings.Fields(c.form("subjects")), ConsentDeadline: c.form("consent_deadline")}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	id, _, err := u.Svc.CreateResolution(c.ctx(), c.a, c.id(), in, c.form("idem"), body)
	if err != nil {
		return err
	}
	return c.done("/resolutions/"+id, "flash.resolution")
}

type resolutionData struct {
	Unlinked  bool // the sign-in names no person, as no can-core one does
	R         *Resolution
	Body      *Body
	Caps      ResolutionCaps
	Votes     []VoteRecord
	Members   []Member
	Meetings  []*Meeting
	Consent   bool
	Voting    bool
	ShowVotes bool
}

func (u *UI) resolutionPage(c *uiCtx) error {
	d := resolutionData{Unlinked: c.a.PersonID == ""}
	var err error
	if d.R, err = u.Svc.GetResolution(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	d.Consent, d.Voting = d.R.Kind == "consent", d.R.Status == ResVoting
	if d.Caps, err = u.Svc.ResolutionCapabilities(c.ctx(), c.a, c.id()); err != nil {
		return err
	}
	if d.Body, err = u.Svc.GetBody(c.ctx(), c.a, d.R.BodyID); err != nil {
		return err
	}
	if d.Caps.Votes {
		if d.Votes, err = u.Svc.ListVotes(c.ctx(), c.a, c.id()); err != nil {
			return err
		}
		d.ShowVotes = true
	}
	if d.Caps.Declare && d.Caps.DeclareForOthers {
		if d.Members, err = u.Svc.ListMembers(c.ctx(), c.a, d.R.BodyID, ""); err != nil {
			return err
		}
	}
	if d.Caps.Edit && !d.Consent {
		if d.Meetings, err = u.Svc.ListMeetings(c.ctx(), c.a, d.R.BodyID); err != nil {
			return err
		}
	}
	return u.view(c, "resolution.html", "res.title", d)
}

// resolutionDone sends the browser back to the resolution after a successful step.
func resolutionDone(c *uiCtx, r *Resolution, err error, flash string) error {
	if err != nil {
		return err
	}
	return c.done("/resolutions/"+r.ID, flash)
}

func (u *UI) resolutionAmend(c *uiCtx) error {
	r, err := u.Svc.AmendResolution(c.ctx(), c.a, c.id(), AmendInput{Title: c.form("title"), Text: c.form("text"), MeetingID: c.form("meeting_id")})
	return resolutionDone(c, r, err, "flash.amended")
}

func (u *UI) resolutionPropose(c *uiCtx) error {
	r, err := u.Svc.ProposeResolution(c.ctx(), c.a, c.id())
	return resolutionDone(c, r, err, "flash.proposed")
}

func (u *UI) resolutionOpen(c *uiCtx) error {
	r, err := u.Svc.OpenVote(c.ctx(), c.a, c.id())
	return resolutionDone(c, r, err, "flash.opened")
}

func (u *UI) resolutionConflict(c *uiCtx) error {
	if _, err := u.Svc.DeclareConflict(c.ctx(), c.a, c.id(), ConflictInput{PersonID: c.form("person_id"), Treatment: c.form("treatment"), Nature: c.form("nature")}); err != nil {
		return err
	}
	return c.done("/resolutions/"+c.id(), "flash.conflict")
}

func (u *UI) resolutionVote(c *uiCtx) error {
	a, err := u.stepUp(c) // a vote never changes
	if err != nil {
		return err
	}
	r, err := u.Svc.CastVote(c.ctx(), a, c.id(), VoteInput{Choice: c.form("choice"), SignatureRef: c.form("signature_ref")})
	if err != nil {
		return err
	}
	if r.SecretBallot {
		// Answered here, with no redirect: a read audited right after the cast would record the order
		// in which ballots were cast (see CastVote).
		return u.view(c, "voted.html", "voted.title", r.ID)
	}
	return c.done("/resolutions/"+r.ID, "flash.voted")
}

func (u *UI) resolutionClose(c *uiCtx) error {
	a, err := u.stepUp(c) // the tally is final
	if err != nil {
		return err
	}
	r, err := u.Svc.CloseVote(c.ctx(), a, c.id())
	return resolutionDone(c, r, err, "flash.closed")
}

func (u *UI) resolutionWithdraw(c *uiCtx) error {
	a, err := u.stepUp(c) // withdrawal is final
	if err != nil {
		return err
	}
	r, err := u.Svc.WithdrawResolution(c.ctx(), a, c.id(), c.form("reason"))
	return resolutionDone(c, r, err, "flash.withdrawn")
}
