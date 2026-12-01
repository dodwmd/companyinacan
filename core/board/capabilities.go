package board

// What a caller may do with one record, for choosing which forms and sections the web UI shows. It
// answers from the same policy functions the Service methods use and grants nothing: every action is
// authorised again by the method that performs it.

import "context"

// SectionCaps is what a caller may do that is not about one record.
type SectionCaps struct {
	CreateEntity, WriteIdentifiers, CreateBody bool
}

// Capabilities answers for the caller as a whole.
func (s *Service) Capabilities(a Actor) SectionCaps {
	return SectionCaps{
		CreateEntity:     Decide(a, ActEntityManage, Fact{}),
		WriteIdentifiers: FieldAccess(a, true, FieldRegNumber, Fact{}),
		CreateBody:       Decide(a, ActBodyManage, Fact{}),
	}
}

// EntityCaps is what the caller may do with one legal entity.
type EntityCaps struct {
	Manage, Identifiers, Registers, Write, Attest, FilingManage, FilingMark bool
}

// EntityCapabilities answers for one entity the caller can see.
func (s *Service) EntityCapabilities(ctx context.Context, a Actor, id string) (EntityCaps, error) {
	_, f, err := s.seeEntity(ctx, a, id)
	if err != nil {
		return EntityCaps{}, err
	}
	return EntityCaps{
		Manage:       Decide(a, ActEntityManage, f),
		Identifiers:  FieldAccess(a, false, FieldRegNumber, f),
		Registers:    Decide(a, ActRegisterRead, f),
		Write:        Decide(a, ActRegisterWrite, f),
		Attest:       Decide(a, ActRegisterAttest, f),
		FilingManage: Decide(a, ActFilingManage, f),
		FilingMark:   Decide(a, ActFilingMark, f),
	}, nil
}

// BodyCaps is what the caller may do with one body.
type BodyCaps struct {
	Members, Schedule, Draft, Resolutions bool
}

// BodyCapabilities answers for one body the caller can see.
func (s *Service) BodyCapabilities(ctx context.Context, a Actor, id string) (BodyCaps, error) {
	if _, err := s.loadBody(ctx, s.db, id); err != nil {
		return BodyCaps{}, err
	}
	f, err := s.bodyFact(ctx, s.db, a, id)
	if err != nil {
		return BodyCaps{}, err
	}
	if err := s.hide(ctx, a, ActBodyRead, f, "body:"+id); err != nil {
		return BodyCaps{}, err
	}
	return BodyCaps{
		Members:     Decide(a, ActMemberManage, f),
		Schedule:    Decide(a, ActMeetingSchedule, f),
		Draft:       Decide(a, ActResolutionDraft, f),
		Resolutions: Decide(a, ActResolutionRead, f),
	}, nil
}

// MeetingCaps is what the caller may see and do with one meeting.
type MeetingCaps struct {
	Status, Agenda, RecordAttendance, Attendance, Quorum, Pack, ManagePack, DraftMinutes, ManageActions bool
}

// MeetingCapabilities answers for one meeting the caller can see.
func (s *Service) MeetingCapabilities(ctx context.Context, a Actor, id string) (MeetingCaps, error) {
	_, f, err := s.seeMeeting(ctx, a, id)
	if err != nil {
		return MeetingCaps{}, err
	}
	return MeetingCaps{
		Status:           Decide(a, ActMeetingSchedule, f),
		Agenda:           Decide(a, ActAgendaManage, f),
		RecordAttendance: Decide(a, ActAttendanceRecord, f),
		Attendance:       Decide(a, ActMinutesRead, f),
		Quorum:           Decide(a, ActPackRead, f) || Decide(a, ActMinutesDraftRead, f),
		Pack:             Decide(a, ActPackRead, f),
		ManagePack:       Decide(a, ActPackManage, f),
		DraftMinutes:     Decide(a, ActMinutesDraft, f),
		ManageActions:    Decide(a, ActActionManage, f),
	}, nil
}

// ResolutionCaps is what the caller may do with one resolution now.
type ResolutionCaps struct {
	Edit, Withdraw, Open, Close, Vote, Declare, DeclareForOthers, Votes bool
}

// ResolutionCapabilities answers for one resolution the caller can see.
func (s *Service) ResolutionCapabilities(ctx context.Context, a Actor, id string) (ResolutionCaps, error) {
	r, f, err := s.seeResolution(ctx, a, id)
	if err != nil {
		return ResolutionCaps{}, err
	}
	draft := r.Status == ResDraft || r.Status == ResProposed
	c := ResolutionCaps{
		Edit:             draft && Decide(a, ActResolutionEdit, f),
		Withdraw:         !r.final() && Decide(a, ActResolutionWithdraw, f),
		Open:             r.Status == ResProposed && Decide(a, ActVoteOpen, f),
		Close:            r.Status == ResVoting && Decide(a, ActVoteClose, f),
		Declare:          draft && Decide(a, ActConflictDeclare, f),
		DeclareForOthers: a.has(RoleSecretary),
		Votes:            FieldAccess(a, false, FieldVoteDetail, f),
	}
	if r.Status == ResVoting && Decide(a, ActVoteCast, f) {
		if c.Vote, err = s.exists(ctx, s.db, `SELECT 1 FROM resolution_voters WHERE resolution_id = ? AND person_id = ?`, id, a.PersonID); err != nil {
			return ResolutionCaps{}, err
		}
	}
	return c, nil
}

// MinutesCaps is what the caller may do with one version of the minutes.
type MinutesCaps struct{ Edit, Approve bool }

// MinutesCapabilities answers for one version the caller can see.
func (s *Service) MinutesCapabilities(ctx context.Context, a Actor, id string) (MinutesCaps, error) {
	m, err := s.loadMinutes(ctx, s.db, id)
	if err != nil {
		return MinutesCaps{}, err
	}
	_, f, err := s.minutesFact(ctx, a, m)
	if err != nil {
		return MinutesCaps{}, err
	}
	act := ActMinutesRead
	if m.Status == "draft" {
		act = ActMinutesDraftRead
	}
	if err := s.hide(ctx, a, act, f, "minutes:"+id); err != nil {
		return MinutesCaps{}, err
	}
	draft := m.Status == "draft"
	return MinutesCaps{Edit: draft && Decide(a, ActMinutesDraft, f), Approve: draft && Decide(a, ActMinutesApprove, f)}, nil
}
