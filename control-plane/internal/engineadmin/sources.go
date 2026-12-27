package engineadmin

// sources.go — the packages a model comes through (internal/modelsource, internal/enginetoken,
// internal/engineingest), answering this package's error type.

import (
	"context"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginetoken"
	"github.com/k-k1/agent-fleet/control-plane/internal/modelsource"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engineSourceErr turns a refusal of internal/modelsource into this package's. Nil stays nil: every
// caller asks `aerr != nil` first.
func engineSourceErr(e *modelsource.APIError) *APIError {
	if e == nil {
		return nil
	}
	return &APIError{Status: e.Status, Code: e.Code, Message: e.Message}
}

func engineIngestResolve(ctx context.Context, src modelsource.Source) (modelsource.Resolved, *APIError) {
	res, err := modelsource.Resolve(ctx, src)
	return res, engineSourceErr(err)
}

func engineIngestList(ctx context.Context, src modelsource.Source, kind string) ([]modelsource.Candidate, *APIError) {
	files, err := modelsource.List(ctx, src, kind)
	return files, engineSourceErr(err)
}

func engineSearchHFPage(ctx context.Context, req modelsource.SearchReq) ([]modelsource.SearchHit, string, *APIError) {
	hits, next, err := modelsource.SearchHFPage(ctx, req)
	return hits, next, engineSourceErr(err)
}

func engineSearchCivitaiPage(ctx context.Context, req modelsource.SearchReq, nsfw bool) ([]modelsource.SearchHit, string, *APIError) {
	hits, next, err := modelsource.SearchCivitaiPage(ctx, req, nsfw)
	return hits, next, engineSourceErr(err)
}

func engineIngestVersions(ctx context.Context, req modelsource.VersionsReq, kind string) (modelsource.VersionsAnswer, *APIError) {
	answer, err := modelsource.Versions(ctx, req, kind)
	return answer, engineSourceErr(err)
}

func engineSourceAllowedForKind(kind string, src modelsource.Source) *APIError {
	return engineSourceErr(modelsource.SourceAllowedForKind(kind, src))
}

// engineTokenErr turns a refusal of internal/enginetoken into this package's. Nil stays nil: every
// caller asks `aerr != nil` first.
func engineTokenErr(e *enginetoken.APIError) *APIError {
	if e == nil {
		return nil
	}
	return &APIError{Status: e.Status, Code: e.Code, Message: e.Message}
}

// engineIngestErr turns a refusal of internal/engineingest into this package's. Nil stays nil: every
// caller asks `aerr != nil` first.
func engineIngestErr(e *engineingest.APIError) *APIError {
	if e == nil {
		return nil
	}
	return &APIError{Status: e.Status, Code: e.Code, Message: e.Message}
}

// engineIngestStarted is engineIngestErr for the calls that answer a job beside the refusal.
func engineIngestStarted(j store.EngineIngestJob, e *engineingest.APIError) (store.EngineIngestJob, *APIError) {
	return j, engineIngestErr(e)
}
