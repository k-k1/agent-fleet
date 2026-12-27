package main

// engine_storage.go — the database half of a stored object, which every reuse decision is made
// against. The bucket half is internal/modelstore. S3 says whether bytes exist, while the database
// says which keys this deployment knows and which models use them (ADR 0072 decision 2).

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/modelfile"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// engineKnownArtifact is the database half of one stored object. artifactIdentity is absent on
// legacy rows on purpose; no amount of matching a human source label can add the missing HF
// revision or Civitai filename after the fact.
type engineKnownArtifact struct {
	S3Key, Source, ArtifactIdentity string
	ModelIDs                        map[string]struct{}
	KVGeom                          modelfile.Geometry
	VaeBundled                      string
	Reusable, Ambiguous             bool
	InFlight                        bool
}

func engineKnownArtifacts(models []store.EngineModel, jobs []store.EngineIngestJob) map[string]*engineKnownArtifact {
	out := map[string]*engineKnownArtifact{}
	add := func(key, modelID, source, identity string, reusable, identityRequired bool, kv modelfile.Geometry, vae string) {
		key = strings.TrimSpace(key)
		if key == "" {
			return
		}
		a := out[key]
		if a == nil {
			a = &engineKnownArtifact{S3Key: key, ModelIDs: map[string]struct{}{}}
			out[key] = a
		}
		if modelID = strings.TrimSpace(modelID); modelID != "" {
			a.ModelIDs[modelID] = struct{}{}
		}
		if a.Source == "" {
			a.Source = strings.TrimSpace(source)
		}
		identity = strings.TrimSpace(identity)
		if identity == "" {
			if identityRequired {
				a.Ambiguous = true
				a.Reusable = false
			}
			return
		}
		if a.ArtifactIdentity != "" && a.ArtifactIdentity != identity {
			a.Ambiguous = true
		} else if a.ArtifactIdentity == "" {
			a.ArtifactIdentity = identity
			a.KVGeom = kv
			a.VaeBundled = vae
		}
		if reusable {
			a.Reusable = true
		}
	}
	for _, model := range models {
		for _, file := range model.Files {
			kv := modelfile.Geometry{}
			if strings.TrimSpace(file.Flag) == "" {
				// 🔴 The ceiling travels with the rest. Reuse REPLACES the freshly read geometry
				// with this one (engineIngestResolve), so leaving it out wrote a 0 over the row's
				// context_ceiling — and a row with no ceiling is offered no re-fit at all.
				kv = modelfile.RowGeometry(model)
			}
			add(file.S3Key, model.ID, file.Source, file.ArtifactIdentity, true, true, kv, file.VaeBundled)
		}
	}
	// Storage queries return newest jobs first. Only the newest successful upload for one key
	// describes its current server-recorded bytes; older jobs are history, not conflicting
	// provenance. A pending upload blocks reuse because it may replace that key after the HEAD.
	latestDone := map[string]bool{}
	for _, job := range jobs {
		key := strings.TrimSpace(job.S3Key)
		if job.State == store.EngineIngestPending || job.State == store.EngineIngestRunning {
			add(job.S3Key, job.ModelID, job.Source, "", false, false, modelfile.Geometry{}, "")
			if a := out[key]; a != nil {
				a.InFlight = true
			}
			continue
		}
		if job.State != store.EngineIngestDone {
			add(job.S3Key, job.ModelID, job.Source, "", false, true, modelfile.Geometry{}, "")
			continue
		}
		if latestDone[key] {
			add(job.S3Key, job.ModelID, job.Source, "", false, false, modelfile.Geometry{}, "")
			continue
		}
		latestDone[key] = true
		var req engineIngestRequest
		if strings.TrimSpace(job.Spec) == "" || json.Unmarshal([]byte(job.Spec), &req) != nil {
			add(job.S3Key, job.ModelID, job.Source, "", false, true, modelfile.Geometry{}, "")
			continue
		}
		add(job.S3Key, job.ModelID, job.Source, req.Resolved.ArtifactIdentity, job.State == store.EngineIngestDone, true,
			req.KVGeom, req.VaeBundled)
	}
	return out
}

func (a engineAdminAPI) engineStorageRows(ctx context.Context, g engineIngestGrant, role string) ([]store.EngineModel, []store.EngineIngestJob, error) {
	if a.mgr == nil || a.mgr.store == nil {
		return nil, nil, nil
	}
	models, err := a.mgr.store.ListEngineModels(ctx, role)
	if err != nil {
		return nil, nil, err
	}
	var jobs []store.EngineIngestJob
	if g.super {
		jobs, err = a.mgr.store.ListEngineIngestJobsForStorage(ctx, role)
	} else {
		jobs, err = a.mgr.store.ListEngineIngestJobsForStorageByTenant(ctx, role, g.tenantID)
	}
	return models, jobs, err
}
