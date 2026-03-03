package observability

import "embed"

//go:embed dashboard_dist/*
var DashboardFS embed.FS
