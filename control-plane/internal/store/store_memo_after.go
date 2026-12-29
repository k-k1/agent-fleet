package store

// Dependencies between messages (ADR 0137, addendum 2026-11-19, part A, steps 1 and 2). A message names
// the messages of its queue it waits for (memo.after_ids), and it may be claimed only once every
// one of them is satisfied. The rule is written twice, once in SQL for the dispatcher's
// statistics (memoEligibleSQL) and once in Go for the claim, the hold and the display
// (AfterDeliverySatisfies): the two must agree, or a threshold opens on messages the claim then
// skips. TestMemoAfterSQLAgreesWithGo pins them together.

// MemoQuickTurnMs is the "ended within a minute" bound of a first turn, in milliseconds: a turn
// with no clean end that ended sooner counts as bad (the breaker of ADR 0137 section 7).
const MemoQuickTurnMs = 60_000

// TurnBad reports whether a delivery's first turn counts as bad: it failed or was aborted, or it
// ended within a minute without a clean end. A quick turn with no recorded outcome (a kind that
// records none) is not bad when the run's last answer says Done:, the only sign of success such a
// kind gives; until that answer is read it is bad only for now (TurnAwaitsAnswer). It says nothing
// about a delivery whose first turn is not recorded (TurnEndedAt "").
func TurnBad(d MemoDelivery) bool {
	switch d.TurnOutcome {
	case "turn-failed", "turn-aborted":
		return true
	case "clean":
		return false
	case "":
		return d.TurnMs < MemoQuickTurnMs && d.AnswerClass != AnswerDone
	}
	return d.TurnMs < MemoQuickTurnMs
}

// TurnAwaitsAnswer reports whether a first turn is bad only for want of an answer not read yet: a
// Done: answer would still clear it. How long to wait for that read is the caller's to bound.
func TurnAwaitsAnswer(d MemoDelivery) bool {
	return d.TurnOutcome == "" && d.AnswerClass == "" && TurnBad(d)
}

// RetiredOverdue reports whether a delivery's tree was retired as overdue: it passed its
// max_task_hours and the overdue retire's condition was frozen, with no progress seen since
// (progress clears retire_gen). A clean close's own retire never sets retire_gen.
func RetiredOverdue(d MemoDelivery) bool { return d.OverdueAt != "" && d.RetireGen != 0 }

// AfterDeliverySatisfies requires a clean close without an overdue retire. A nonempty snapshot of
// merged PRs can prove completion even after a failed first turn. Without PRs, a good first turn
// and a Done answer are both needed because a run that stopped part way can also close cleanly.
// The caller checks that the delivery delivered the prerequisite.
func AfterDeliverySatisfies(d MemoDelivery) bool {
	if d.State != DeliveryClosed || d.Outcome != DeliveryClean || RetiredOverdue(d) {
		return false
	}
	return d.PRState == PRStateMerged ||
		(d.PRState == PRStateNone && d.TurnEndedAt != "" && !TurnBad(d) && d.AnswerClass == AnswerDone)
}

// CanConfirmPrerequisite excludes runs that can still hand their messages back to the queue.
func CanConfirmPrerequisite(d MemoDelivery) bool {
	return d.State == DeliveryClosed && d.Outcome != DeliveryDeferred && d.Outcome != DeliveryWake
}

func (t memoTx) ConfirmMemoDelivery(id, deliveryID string) (bool, error) {
	return affected(t.q.ExecContext(t.ctx, `UPDATE memo SET confirmed_delivery_id=?
		WHERE id=? AND membership_id=? AND state=? AND delivery_id=? AND delivery_id<>''`,
		deliveryID, id, t.mid, MemoStateDelivered, deliveryID))
}

// memoPrereqSatisfiedSQL mirrors memoafter.prereq for eligible prerequisite rows. A quick turn with
// no recorded outcome passes the turn's part because answer_class='done' is required beside it
// (TurnBad).
const memoPrereqSatisfiedSQL = `p.state='delivered' AND p.delivery_id<>'' AND EXISTS (SELECT 1 FROM memo_delivery d
	  WHERE d.id=p.delivery_id AND d.membership_id=p.membership_id AND d.state='closed'
	    AND ((p.confirmed_delivery_id=d.id AND d.outcome NOT IN ('deferred','wake'))
	      OR (d.outcome='clean' AND NOT (d.overdue_at<>'' AND d.retire_gen<>0)
	        AND (d.pr_state='merged'
	          OR (d.turn_ended_at<>'' AND d.turn_outcome NOT IN ('turn-failed','turn-aborted') AND (d.turn_outcome IN ('','clean') OR d.turn_ms>=60000)
	            AND d.pr_state='none' AND d.answer_class='done')))))`

// memoEligibleSQL holds for a pending row m whose prerequisites are all satisfied. after_ids is a
// JSON array of hex ids with no duplicate (the API refuses one), so its element count is its
// commas plus one, and an id is found in it by its quoted form. Only rows of m's own bucket count:
// a prerequisite moved out of the queue is not satisfied.
const memoEligibleSQL = `(m.after_ids='' OR (SELECT COUNT(*) FROM memo p WHERE p.membership_id=m.membership_id
	  AND p.repo=m.repo AND p.category=m.category AND m.after_ids LIKE '%"' || p.id || '"%' AND ` + memoPrereqSatisfiedSQL + `)
	  = LENGTH(m.after_ids) - LENGTH(REPLACE(m.after_ids, ',', '')) + 1)`

// memoNotBeforeSQL holds for a row m that waits for no time at ? (a DeliveryTS, given twice): a
// message handed back (ADR 0137, addendum 2026-11-19, part B) is eligible only once its not_before
// has passed, and one that carries a start time (addendum 2026-11-22) once its start_after has.
// memoafter.Waits says the same in Go. Both are written in DeliveryTS's fixed width, so the text
// order is the time order.
const memoNotBeforeSQL = `((m.not_before='' OR m.not_before<=?) AND (m.start_after='' OR m.start_after<=?))`

// memoClaimableSQL holds for a pending row m that no hand send or delivery holds: the rows pendingOf
// and the claim look at. The statistics count only those, so a row in a hand send neither reads as
// blocked or as the next one to run, nor enables "Run now" for a claim that would skip it.
const memoClaimableSQL = `(m.sent_at='' AND m.send_token='' AND m.delivery_id='')`

// memoWaitUntilSQL is the later of a row m's two times: the time it becomes claimable when either
// is still ahead. An empty one sorts below every stamp.
const memoWaitUntilSQL = `(CASE WHEN m.not_before>m.start_after THEN m.not_before ELSE m.start_after END)`
