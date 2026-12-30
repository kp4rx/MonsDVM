package engine

import "monsdvm/internal/mode"

// modeHandlers creates the handler of each mode.
var modeHandlers = map[mode.ID]func(mode.Deps) mode.Handler{}
