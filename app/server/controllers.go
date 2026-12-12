package server

import (
	alerts "td-alerts/app/alerts/controller"
	"td-alerts/app/api"
	daily "td-alerts/app/daily/controller"
	rules "td-alerts/app/rules/controller"
	stream "td-alerts/app/stream/controller"
)

// Aliases give each embedded controller a distinct field name in Controllers.
type (
	RulesController  = rules.Controller
	AlertsController = alerts.Controller
	DailyController  = daily.Controller
	StreamController = stream.Controller
)

// Controllers composes the module controllers into the generated strict server interface. Each
// module implements its own operations; a module fills its controller without touching this file.
type Controllers struct {
	*RulesController
	*AlertsController
	*DailyController
	*StreamController
	Health
}

var _ api.StrictServerInterface = Controllers{}
