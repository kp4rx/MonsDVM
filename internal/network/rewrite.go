// Portions of this file are a Go port of, or are derived from, DMRGateway
// (https://github.com/g4klx/DMRGateway):
//   DMRGateway.cpp, RewriteTG.cpp, RewritePC.cpp, RewriteType.cpp,
//   RewriteSrc.cpp, PassAllTG.cpp, PassAllPC.cpp
//
// Copyright (C) 2015-2021,2023-2026 Jonathan Naylor G4KLX
// Copyright (C) 2025-2026 Adrian Musceac YO8RZZ
//
// The original is licensed under the GNU General Public License, version 2 or later.
// Modified and translated to Go for MonsDVM, 2026.
// See CREDITS.md and LICENSES/GPL-2.0.txt.

package network

import (
	"sync"

	"monsdvm/internal/config"
	"monsdvm/internal/model"
)

type rewriteKind uint8

const (
	ruleTG rewriteKind = iota
	rulePC
	ruleType
	ruleSrc
	rulePassAllTG
	rulePassAllPC
)

type compiledRule struct {
	kind       rewriteKind
	fromSlot   uint8
	fromStart  uint32
	fromEnd    uint32
	toSlot     uint8
	toStart    uint32
	lcRewriter lcRewriter
}

func (r *compiledRule) process(frame *model.DMRFrame) bool {
	switch r.kind {
	case ruleTG:
		if frame.FLCO != model.FLCOGroup || frame.SlotNo != r.fromSlot || frame.DstID < r.fromStart || frame.DstID > r.fromEnd {
			return false
		}
		if r.fromSlot != r.toSlot {
			frame.SlotNo = r.toSlot
		}
		if r.fromStart != r.toStart {
			frame.DstID = frame.DstID + r.toStart - r.fromStart
			r.lcRewriter.processMessage(frame)
		}
		return true

	case rulePC:
		if frame.FLCO != model.FLCOUserUser || frame.SlotNo != r.fromSlot || frame.DstID < r.fromStart || frame.DstID > r.fromEnd {
			return false
		}
		if r.fromSlot != r.toSlot {
			frame.SlotNo = r.toSlot
		}
		if r.fromStart != r.toStart {
			frame.DstID = frame.DstID + r.toStart - r.fromStart
			r.lcRewriter.processMessage(frame)
		}
		return true

	case ruleType:
		if frame.FLCO != model.FLCOGroup || frame.SlotNo != r.fromSlot || frame.DstID < r.fromStart || frame.DstID > r.fromEnd {
			return false
		}
		if r.fromSlot != r.toSlot {
			frame.SlotNo = r.toSlot
		}
		if r.fromStart != r.toStart {
			frame.DstID = frame.DstID + r.toStart - r.fromStart
		}
		frame.FLCO = model.FLCOUserUser
		r.lcRewriter.processMessage(frame)
		return true

	case ruleSrc:
		if frame.FLCO != model.FLCOUserUser || frame.SlotNo != r.fromSlot || frame.SrcID < r.fromStart || frame.SrcID > r.fromEnd {
			return false
		}
		if r.fromSlot != r.toSlot {
			frame.SlotNo = r.toSlot
		}
		frame.DstID = r.toStart
		frame.FLCO = model.FLCOGroup
		r.lcRewriter.processMessage(frame)
		return true

	case rulePassAllTG:
		return frame.FLCO == model.FLCOGroup && frame.SlotNo == r.fromSlot

	case rulePassAllPC:
		return frame.FLCO == model.FLCOUserUser && frame.SlotNo == r.fromSlot
	}
	return false
}

// RewriteEngine implements the DMRGateway rewrite pipeline for a single DMR network.
//
// Matching DMRGateway.cpp semantics:
//   - RF -> Net is split into two phases so Gateway can evaluate explicit rewrites
//     across ALL networks before falling back to PassAllTG/PassAllPC on any network:
//       1. ProcessRFExplicit: TGRewrite, PCRewrite, TypeRewrite
//       2. ProcessRFPassAll:  PassAllTG, PassAllPC
//   - Net -> RF evaluates:
//       1. TGRewrite (symmetric reverse: to -> from)
//       2. SrcRewrite (Private SrcID -> Group DstID)
//       3. PCRewrite (symmetric reverse: to -> from)
//       4. PassAllTG
//       5. PassAllPC
//
// Whenever a rule modifies DstID or FLCO, the 33-byte DMR payload's FullLC / EmbeddedLC /
// CSBK / DataHeader is also rewritten to match.
type RewriteEngine struct {
	mu           sync.Mutex
	name         string
	rfExplicit   []*compiledRule
	rfPassAll    []*compiledRule
	netRules     []*compiledRule
}

// NewRewriteEngine compiles a NetworkConfig's rewrite rules into a RewriteEngine.
func NewRewriteEngine(netCfg config.NetworkConfig) *RewriteEngine {
	e := &RewriteEngine{
		name: netCfg.Name,
	}

	clampRange := func(rng uint32) uint32 {
		if rng == 0 {
			return 1
		}
		return rng
	}

	// 1. TGRewrite: symmetric RF->Net (from->to) and Net->RF (to->from).
	for _, r := range netCfg.TGRewrites {
		if r.FromSlot < 1 || r.FromSlot > 2 || r.ToSlot < 1 || r.ToSlot > 2 {
			continue
		}
		rng := clampRange(r.Range)
		e.rfExplicit = append(e.rfExplicit, &compiledRule{
			kind:      ruleTG,
			fromSlot:  r.FromSlot,
			fromStart: r.FromID,
			fromEnd:   r.FromID + rng - 1,
			toSlot:    r.ToSlot,
			toStart:   r.ToID,
		})
		e.netRules = append(e.netRules, &compiledRule{
			kind:      ruleTG,
			fromSlot:  r.ToSlot,
			fromStart: r.ToID,
			fromEnd:   r.ToID + rng - 1,
			toSlot:    r.FromSlot,
			toStart:   r.FromID,
		})
	}

	// 2. PCRewrite: RF->Net (from->to); reverse Net->RF (to->from) added after SrcRewrite.
	for _, r := range netCfg.PCRewrites {
		if r.FromSlot < 1 || r.FromSlot > 2 || r.ToSlot < 1 || r.ToSlot > 2 {
			continue
		}
		rng := clampRange(r.Range)
		e.rfExplicit = append(e.rfExplicit, &compiledRule{
			kind:      rulePC,
			fromSlot:  r.FromSlot,
			fromStart: r.FromID,
			fromEnd:   r.FromID + rng - 1,
			toSlot:    r.ToSlot,
			toStart:   r.ToID,
		})
	}

	// 3. TypeRewrite: RF->Net Group -> Private.
	for _, r := range netCfg.TypeRewrites {
		if r.FromSlot < 1 || r.FromSlot > 2 || r.ToSlot < 1 || r.ToSlot > 2 {
			continue
		}
		rng := clampRange(r.Range)
		e.rfExplicit = append(e.rfExplicit, &compiledRule{
			kind:      ruleType,
			fromSlot:  r.FromSlot,
			fromStart: r.FromID,
			fromEnd:   r.FromID + rng - 1,
			toSlot:    r.ToSlot,
			toStart:   r.ToID,
		})
	}

	// 4. SrcRewrite: Net->RF Private SrcID -> Group DstID.
	for _, r := range netCfg.SrcRewrites {
		if r.FromSlot < 1 || r.FromSlot > 2 || r.ToSlot < 1 || r.ToSlot > 2 {
			continue
		}
		rng := clampRange(r.Range)
		e.netRules = append(e.netRules, &compiledRule{
			kind:      ruleSrc,
			fromSlot:  r.FromSlot,
			fromStart: r.FromID,
			fromEnd:   r.FromID + rng - 1,
			toSlot:    r.ToSlot,
			toStart:   r.ToID,
		})
	}

	// 5. Reverse PCRewrite for Net->RF (evaluated after SrcRewrite so BM 4000 SrcRewrites take precedence).
	for _, r := range netCfg.PCRewrites {
		if r.FromSlot < 1 || r.FromSlot > 2 || r.ToSlot < 1 || r.ToSlot > 2 {
			continue
		}
		rng := clampRange(r.Range)
		e.netRules = append(e.netRules, &compiledRule{
			kind:      rulePC,
			fromSlot:  r.ToSlot,
			fromStart: r.ToID,
			fromEnd:   r.ToID + rng - 1,
			toSlot:    r.FromSlot,
			toStart:   r.FromID,
		})
	}

	// 6. PassAllTG: RF pass-all phase & Net fallback.
	for _, slot := range netCfg.PassAllTG {
		if slot != 1 && slot != 2 {
			continue
		}
		e.rfPassAll = append(e.rfPassAll, &compiledRule{
			kind:     rulePassAllTG,
			fromSlot: slot,
		})
		e.netRules = append(e.netRules, &compiledRule{
			kind:     rulePassAllTG,
			fromSlot: slot,
		})
	}

	// 7. PassAllPC: RF pass-all phase & Net fallback.
	for _, slot := range netCfg.PassAllPC {
		if slot != 1 && slot != 2 {
			continue
		}
		e.rfPassAll = append(e.rfPassAll, &compiledRule{
			kind:     rulePassAllPC,
			fromSlot: slot,
		})
		e.netRules = append(e.netRules, &compiledRule{
			kind:     rulePassAllPC,
			fromSlot: slot,
		})
	}

	return e
}

// ProcessRFExplicit runs explicit RF->Net rules (TGRewrite, PCRewrite, TypeRewrite).
// Returns true if a rule matched (and mutated frame in place).
func (e *RewriteEngine) ProcessRFExplicit(frame *model.DMRFrame) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.rfExplicit {
		if r.process(frame) {
			return true
		}
	}
	return false
}

// ProcessRFPassAll runs RF->Net PassAll rules (PassAllTG, PassAllPC).
func (e *RewriteEngine) ProcessRFPassAll(frame *model.DMRFrame) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.rfPassAll {
		if r.process(frame) {
			return true
		}
	}
	return false
}

// ProcessRF runs explicit RF->Net rules followed by PassAll rules for single-network use.
func (e *RewriteEngine) ProcessRF(frame *model.DMRFrame) bool {
	if e.ProcessRFExplicit(frame) {
		return true
	}
	return e.ProcessRFPassAll(frame)
}

// ProcessNet runs Net->RF rewrite rules (reverse TGRewrite, SrcRewrite, reverse PCRewrite, PassAllTG, PassAllPC).
// Returns true if a rule matched (and mutated frame in place).
func (e *RewriteEngine) ProcessNet(frame *model.DMRFrame) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.netRules {
		if r.process(frame) {
			return true
		}
	}
	return false
}
