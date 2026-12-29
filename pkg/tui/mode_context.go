package tui

// GraphPlanModeSystemContext returns the hidden per-turn system context the
// TUI sends for Graph-Optimized Plan turns. It is exported so other local
// front ends (the desktop session child) send exactly the same instruction.
func GraphPlanModeSystemContext() string { return graphPlanModeSystemContext }
