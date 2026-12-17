package audit

// Work ledger events (ADR 0008). Every task transition is one of these, with
// the actor who caused it and the person the work is for.
const (
	WorkGoalCreated      = "work.goal_created"
	WorkGoalFinished     = "work.goal_finished"
	WorkTasksPlanned     = "work.tasks_planned"
	WorkTaskReady        = "work.task_ready"
	WorkTaskStarted      = "work.task_started"
	WorkTaskRefused      = "work.task_refused"
	WorkTaskReported     = "work.task_reported"
	WorkTaskVerification = "work.task_verification"
	WorkTaskDone         = "work.task_done"
	WorkTaskFailed       = "work.task_failed"
	WorkTaskRetried      = "work.task_retried"
	WorkTaskCancelled    = "work.task_cancelled"
	WorkTaskReset        = "work.task_reset"
)
