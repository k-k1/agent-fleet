package main

import (
	"context"
	"errors"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpsrv"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// memoMCPFace is the memo part of mcpsrv.CP.
type memoMCPFace struct{ cp memoCP }

func (f memoMCPFace) MemoList(ctx context.Context, membershipID string) (any, error) {
	return memoListFor(ctx, f.cp.Store(), membershipID)
}

// The memo methods below are the /mcp face: memoFaceMCP is fixed here, and the producer is
// the connection id mcpsrv reads from the authenticated principal.
func (f memoMCPFace) MemoCreate(ctx context.Context, mv store.MembershipView, connection, repo, category, kind, body, refPath string, ref *mcpsrv.MemoRef, after []string, startAfter string, recipe mcpsrv.MemoRecipe, runNext bool) (any, error) {
	dto, _, aerr := memoCreateVia(ctx, f.cp.Store(), mv, memoDTO{
		Repo: repo, Category: category, Kind: kind, Body: body, RefPath: refPath, Reference: memoRefFromMCP(ref), After: after,
		StartAfter: startAfter, AgentKind: derefStr(recipe.AgentKind), Model: derefStr(recipe.Model),
		Effort: derefStr(recipe.Effort), Route: derefStr(recipe.Route), RunNext: runNext,
	}, memoVia{face: memoFaceMCP, producer: connection, askModel: memoModelAsk(ctx, f.cp, mv.MembershipID)})
	if aerr != nil {
		return nil, errors.New(aerr.message)
	}
	return dto, nil
}

func (f memoMCPFace) MemoUpdate(ctx context.Context, membershipID, id string, repo, category, body, refPath *string, position *int, ref *mcpsrv.MemoRef, after *[]string, startAfter *string, recipe mcpsrv.MemoRecipe) (any, error) {
	dto, aerr := memoUpdateFor(ctx, f.cp.Store(), membershipID, id, memoPatch{
		Repo: repo, Category: category, Body: body, RefPath: refPath, Position: position, Reference: memoRefFromMCP(ref), After: after,
		StartAfter: startAfter, AgentKind: recipe.AgentKind, Model: recipe.Model, Effort: recipe.Effort, Route: recipe.Route,
	}, memoVia{face: memoFaceMCP, askModel: memoModelAsk(ctx, f.cp, membershipID)})
	if aerr != nil {
		return nil, errors.New(aerr.message)
	}
	return dto, nil
}

// memoRefFromMCP is a tool's reference as the memo core takes it: nil stays absent, and an empty
// one stays an object with all three fields empty, which a patch reads as "clear".
func memoRefFromMCP(r *mcpsrv.MemoRef) *memoRefWire {
	if r == nil {
		return nil
	}
	return &memoRefWire{Provider: r.Provider, Key: r.Key, URL: r.URL}
}

func (f memoMCPFace) MemoFlush(ctx context.Context, rt runtime.Runtime, membershipID, sessionName string, ids []string) (map[string]any, error) {
	out, aerr := memoFlushFor(ctx, f.cp, f.cp.Store(), rt, membershipID, sessionName, ids, "", false, memoVia{face: memoFaceMCP})
	if aerr != nil {
		return nil, errors.New(aerr.message)
	}
	return out, nil
}

func (f memoMCPFace) MemoDelete(ctx context.Context, membershipID, id string) error {
	if aerr := memoDeleteFor(ctx, f.cp.Store(), membershipID, id, memoVia{face: memoFaceMCP}); aerr != nil {
		return errors.New(aerr.message)
	}
	return nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
