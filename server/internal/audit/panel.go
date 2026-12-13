package audit

// Review panel events (P1.19): a crew member asked for the panel on a merge
// request, and the panel finished (its comment posted) or did not.
const (
	ReviewPanelRequested = "review_panel.requested"
	ReviewPanelFinished  = "review_panel.finished"
)
