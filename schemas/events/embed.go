// Package events embeds the JSON Schemas of platform events.
package events

import _ "embed"

// LeadCreatedV1 is the JSON Schema of the lead.created.v1 event.
//
//go:embed lead.created.v1.json
var LeadCreatedV1 []byte

// TicketCreatedV1 is the JSON Schema of the ticket.created.v1 event.
//
//go:embed ticket.created.v1.json
var TicketCreatedV1 []byte

// SubscriberAddedV1 is the JSON Schema of the subscriber.added.v1 event.
//
//go:embed subscriber.added.v1.json
var SubscriberAddedV1 []byte

// WorkIssueCreatedV1 is the JSON Schema of the work.issue.created.v1 event.
//
//go:embed work.issue.created.v1.json
var WorkIssueCreatedV1 []byte

// WorkIssueUpdatedV1 is the JSON Schema of the work.issue.updated.v1 event.
//
//go:embed work.issue.updated.v1.json
var WorkIssueUpdatedV1 []byte

// WorkIssueTransitionedV1 is the JSON Schema of the work.issue.transitioned.v1 event.
//
//go:embed work.issue.transitioned.v1.json
var WorkIssueTransitionedV1 []byte

// WorkIssuePriorityChangedV1 is the JSON Schema of the work.issue.priority_changed.v1 event.
//
//go:embed work.issue.priority_changed.v1.json
var WorkIssuePriorityChangedV1 []byte

// WorkCommentCreatedV1 is the JSON Schema of the work.comment.created.v1 event.
//
//go:embed work.comment.created.v1.json
var WorkCommentCreatedV1 []byte

// PersonCreatedV1 is the JSON Schema of the person.created.v1 event.
//
//go:embed person.created.v1.json
var PersonCreatedV1 []byte

// PersonStatusChangedV1 is the JSON Schema of the person.status_changed.v1 event.
//
//go:embed person.status_changed.v1.json
var PersonStatusChangedV1 []byte

// PersonOffboardedV1 is the JSON Schema of the person.offboarded.v1 event.
//
//go:embed person.offboarded.v1.json
var PersonOffboardedV1 []byte

// OneOnOneScheduledV1 is the JSON Schema of the oneonone.scheduled.v1 event.
//
//go:embed oneonone.scheduled.v1.json
var OneOnOneScheduledV1 []byte

// GoalUpdatedV1 is the JSON Schema of the goal.updated.v1 event.
//
//go:embed goal.updated.v1.json
var GoalUpdatedV1 []byte

// ChecklistTaskCompletedV1 is the JSON Schema of the checklist.task_completed.v1 event.
//
//go:embed checklist.task_completed.v1.json
var ChecklistTaskCompletedV1 []byte

// ApprovalRequestedV1 is the JSON Schema of the approval.requested.v1 event.
//
//go:embed approval.requested.v1.json
var ApprovalRequestedV1 []byte

// ApprovalDecidedV1 is the JSON Schema of the approval.decided.v1 event.
//
//go:embed approval.decided.v1.json
var ApprovalDecidedV1 []byte

// NotificationSentV1 is the JSON Schema of the notification.sent.v1 event.
//
//go:embed notification.sent.v1.json
var NotificationSentV1 []byte

// PersonErasedV1 is the JSON Schema of the person.erased.v1 event.
//
//go:embed person.erased.v1.json
var PersonErasedV1 []byte

// JobOpenedV1 is the JSON Schema of the job.opened.v1 event.
//
//go:embed job.opened.v1.json
var JobOpenedV1 []byte

// ApplicationReceivedV1 is the JSON Schema of the application.received.v1 event.
//
//go:embed application.received.v1.json
var ApplicationReceivedV1 []byte

// ApplicationStageChangedV1 is the JSON Schema of the application.stage_changed.v1 event.
//
//go:embed application.stage_changed.v1.json
var ApplicationStageChangedV1 []byte

// CandidateHiredV1 is the JSON Schema of the candidate.hired.v1 event.
//
//go:embed candidate.hired.v1.json
var CandidateHiredV1 []byte

// InvoiceSentV1 is the JSON Schema of the invoice.sent.v1 event.
//
//go:embed invoice.sent.v1.json
var InvoiceSentV1 []byte

// InvoicePaidV1 is the JSON Schema of the invoice.paid.v1 event.
//
//go:embed invoice.paid.v1.json
var InvoicePaidV1 []byte

// ContractSignedV1 is the JSON Schema of the contract.signed.v1 event.
//
//go:embed contract.signed.v1.json
var ContractSignedV1 []byte

// ContractExpiringV1 is the JSON Schema of the contract.expiring.v1 event.
//
//go:embed contract.expiring.v1.json
var ContractExpiringV1 []byte

// TimesheetApprovedV1 is the JSON Schema of the timesheet.approved.v1 event.
//
//go:embed timesheet.approved.v1.json
var TimesheetApprovedV1 []byte

// ExpenseApprovedV1 is the JSON Schema of the expense.approved.v1 event.
//
//go:embed expense.approved.v1.json
var ExpenseApprovedV1 []byte

// EquityGrantApprovedV1 is the JSON Schema of the equity.grant.approved.v1 event.
//
//go:embed equity.grant.approved.v1.json
var EquityGrantApprovedV1 []byte

// EquityGrantVestedV1 is the JSON Schema of the equity.grant.vested.v1 event.
//
//go:embed equity.grant.vested.v1.json
var EquityGrantVestedV1 []byte

// EquityExerciseRecordedV1 is the JSON Schema of the equity.exercise.recorded.v1 event.
//
//go:embed equity.exercise.recorded.v1.json
var EquityExerciseRecordedV1 []byte

// ReviewCycleOpenedV1 is the JSON Schema of the review.cycle.opened.v1 event.
//
//go:embed review.cycle.opened.v1.json
var ReviewCycleOpenedV1 []byte

// ReviewReleasedV1 is the JSON Schema of the review.released.v1 event.
//
//go:embed review.released.v1.json
var ReviewReleasedV1 []byte

// TimeOffApprovedV1 is the JSON Schema of the timeoff.approved.v1 event.
//
//go:embed timeoff.approved.v1.json
var TimeOffApprovedV1 []byte

// TimeOffCancelledV1 is the JSON Schema of the timeoff.cancelled.v1 event.
//
//go:embed timeoff.cancelled.v1.json
var TimeOffCancelledV1 []byte

// ProvisionStepCompletedV1 is the JSON Schema of the provision.step.completed.v1 event.
//
//go:embed provision.step.completed.v1.json
var ProvisionStepCompletedV1 []byte

// ProvisionFailedV1 is the JSON Schema of the provision.failed.v1 event.
//
//go:embed provision.failed.v1.json
var ProvisionFailedV1 []byte

// BoardMeetingScheduledV1 is the JSON Schema of the board.meeting.scheduled.v1 event.
//
//go:embed board.meeting.scheduled.v1.json
var BoardMeetingScheduledV1 []byte

// BoardResolutionPassedV1 is the JSON Schema of the board.resolution.passed.v1 event.
//
//go:embed board.resolution.passed.v1.json
var BoardResolutionPassedV1 []byte

// EntityFilingDueV1 is the JSON Schema of the entity.filing.due.v1 event.
//
//go:embed entity.filing.due.v1.json
var EntityFilingDueV1 []byte

// FileUploadedV1 is the JSON Schema of the file.uploaded.v1 event.
//
//go:embed file.uploaded.v1.json
var FileUploadedV1 []byte

// FileSharedV1 is the JSON Schema of the file.shared.v1 event.
//
//go:embed file.shared.v1.json
var FileSharedV1 []byte

// FileDeletedV1 is the JSON Schema of the file.deleted.v1 event.
//
//go:embed file.deleted.v1.json
var FileDeletedV1 []byte

// FileInfectedV1 is the JSON Schema of the file.infected.v1 event.
//
//go:embed file.infected.v1.json
var FileInfectedV1 []byte

// JournalPostedV1 is the JSON Schema of the journal.posted.v1 event.
//
//go:embed journal.posted.v1.json
var JournalPostedV1 []byte

// BankStatementImportedV1 is the JSON Schema of the bank.statement.imported.v1 event.
//
//go:embed bank.statement.imported.v1.json
var BankStatementImportedV1 []byte

// LeadErasedV1 is the JSON Schema of the lead.erased.v1 event.
//
//go:embed lead.erased.v1.json
var LeadErasedV1 []byte

// InvoiceOverdueV1 is the JSON Schema of the invoice.overdue.v1 event.
//
//go:embed invoice.overdue.v1.json
var InvoiceOverdueV1 []byte

// ContractDeclinedV1 is the JSON Schema of the contract.declined.v1 event.
//
//go:embed contract.declined.v1.json
var ContractDeclinedV1 []byte

// ExpenseSubmittedV1 is the JSON Schema of the expense.submitted.v1 event.
//
//go:embed expense.submitted.v1.json
var ExpenseSubmittedV1 []byte

// ExpenseDecidedV1 is the JSON Schema of the expense.decided.v1 event.
//
//go:embed expense.decided.v1.json
var ExpenseDecidedV1 []byte

// TimesheetSubmittedV1 is the JSON Schema of the timesheet.submitted.v1 event.
//
//go:embed timesheet.submitted.v1.json
var TimesheetSubmittedV1 []byte

// TimesheetDecidedV1 is the JSON Schema of the timesheet.decided.v1 event.
//
//go:embed timesheet.decided.v1.json
var TimesheetDecidedV1 []byte

// WorkIssueP0V1 is the JSON Schema of the work.issue.p0.v1 event.
//
//go:embed work.issue.p0.v1.json
var WorkIssueP0V1 []byte

// TimeOffRequestedV1 is the JSON Schema of the timeoff.requested.v1 event.
//
//go:embed timeoff.requested.v1.json
var TimeOffRequestedV1 []byte

// TimeOffDecidedV1 is the JSON Schema of the timeoff.decided.v1 event.
//
//go:embed timeoff.decided.v1.json
var TimeOffDecidedV1 []byte

// PolicyAckRequestedV1 is the JSON Schema of the policy.ack_requested.v1 event.
//
//go:embed policy.ack_requested.v1.json
var PolicyAckRequestedV1 []byte

// PolicyAckOverdueV1 is the JSON Schema of the policy.ack_overdue.v1 event.
//
//go:embed policy.ack_overdue.v1.json
var PolicyAckOverdueV1 []byte
