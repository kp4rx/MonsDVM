package engine

import (
	"monsdvm/internal/dstar"
	"monsdvm/internal/m17"
	"monsdvm/internal/mode"
	"monsdvm/internal/nxdn"
	"monsdvm/internal/p25"
	"monsdvm/internal/pocsag"
	"monsdvm/internal/ysf"
)

// modeHandlers creates the handler of each mode.
var modeHandlers = map[mode.ID]func(mode.Deps) mode.Handler{
	mode.YSF:    func(d mode.Deps) mode.Handler { return ysf.New(d) },
	mode.DStar:  func(d mode.Deps) mode.Handler { return dstar.New(d) },
	mode.M17:    func(d mode.Deps) mode.Handler { return m17.New(d) },
	mode.POCSAG: func(d mode.Deps) mode.Handler { return pocsag.New(d) },
	mode.NXDN:   func(d mode.Deps) mode.Handler { return nxdn.New(d) },
	mode.P25:    func(d mode.Deps) mode.Handler { return p25.New(d) },
}
