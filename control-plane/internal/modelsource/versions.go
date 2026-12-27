package modelsource

// Model versions for the repository/model selected in the ingest catalogue.

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type VersionsReq struct {
	Source   string `json:"source"`
	Ref      string `json:"ref"`
	ModelRef string `json:"model_ref"`
}

type Version struct {
	Ref         string `json:"ref"`
	Name        string `json:"name"`
	PublishedAt string `json:"published_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	// Bytes is the version's own model file, when the listing carries one. 0 means the listing
	// did not say — which the panel draws as "size unknown" and never as "nothing to download".
	// The authority on a size is still the resolve, which reads the version document itself.
	Bytes int64 `json:"bytes,omitempty"`
}

type VersionsAnswer struct {
	Versions []Version `json:"versions"`
	// ModelRef is the model these versions belong to, as the CP resolved it. Sent because the
	// caller may not have had it: a registered row records the VERSION id and nothing else
	// (`civitai:<id>`), and the model id is a different number — the panel needs it to open the
	// ingest form on a chosen version.
	ModelRef string `json:"model_ref,omitempty"`
}

type hfVersionDoc struct {
	CreatedAt    string `json:"createdAt"`
	LastModified string `json:"lastModified"`
}

type civitaiVersionsDoc struct {
	ID            int `json:"id"`
	ModelVersions []struct {
		ID          int    `json:"id"`
		Name        string `json:"name"`
		PublishedAt string `json:"publishedAt"`
		UpdatedAt   string `json:"updatedAt"`
		// The same shape the by-id version document answers (source.go), read here for
		// the size alone. 🔴 The list document is documented nowhere and carries fewer fields
		// than the by-id one (search.go says so, measured); a version whose files
		// it leaves out answers 0, and the panel says so rather than guessing.
		Files []struct {
			Name   string  `json:"name"`
			SizeKB float64 `json:"sizeKB"`
			Type   string  `json:"type"`
		} `json:"files"`
	} `json:"modelVersions"`
}

func Versions(ctx context.Context, req VersionsReq, kind string) (VersionsAnswer, *APIError) {
	source := strings.TrimSpace(req.Source)
	switch source {
	case "hf":
		return hfVersions(ctx, req)
	case "civitai":
		if aerr := SourceAllowedForKind(kind, Source{Civitai: &Civitai{}}); aerr != nil {
			return VersionsAnswer{}, aerr
		}
		return civitaiVersions(ctx, req)
	default:
		return VersionsAnswer{}, &APIError{http.StatusBadRequest, codeBadSource,
			"source has to be hf or civitai"}
	}
}

func SourceAllowedForKind(kind string, source Source) *APIError {
	if kind == "gguf" && source.Civitai != nil {
		return &APIError{http.StatusBadRequest, codeBadSource,
			"Civitai cannot be used with an LLM engine"}
	}
	return nil
}

func hfVersions(ctx context.Context, req VersionsReq) (VersionsAnswer, *APIError) {
	ref := strings.Trim(strings.TrimSpace(req.Ref), "/")
	modelRef := strings.Trim(strings.TrimSpace(req.ModelRef), "/")
	if modelRef == "" {
		modelRef = ref
	}
	if ref != "" && ref != modelRef {
		return VersionsAnswer{}, &APIError{http.StatusBadRequest, codeBadSource,
			"the Hugging Face ref and model_ref must name the same repository"}
	}
	path, ok := hfRepoPath(modelRef)
	if !ok {
		return VersionsAnswer{}, &APIError{http.StatusBadRequest, codeBadSource,
			"Hugging Face needs a repository"}
	}
	values := url.Values{}
	values.Add("expand[]", "createdAt")
	values.Add("expand[]", "lastModified")
	var doc hfVersionDoc
	if aerr := getJSON(ctx, HFBase+"/api/models/"+path+"?"+values.Encode(), &doc); aerr != nil {
		return VersionsAnswer{}, aerr
	}
	return VersionsAnswer{ModelRef: modelRef, Versions: []Version{{
		Ref: "main", Name: "main",
		PublishedAt: strings.TrimSpace(doc.CreatedAt), UpdatedAt: strings.TrimSpace(doc.LastModified),
	}}}, nil
}

func hfRepoPath(repo string) (string, bool) {
	parts := strings.Split(repo, "/")
	if len(parts) < 1 || len(parts) > 2 {
		return "", false
	}
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", false
		}
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/"), true
}

func civitaiVersions(ctx context.Context, req VersionsReq) (VersionsAnswer, *APIError) {
	selected := 0
	if ref := strings.TrimSpace(req.Ref); ref != "" {
		parsed, err := strconv.Atoi(ref)
		if err != nil || parsed <= 0 {
			return VersionsAnswer{}, &APIError{http.StatusBadRequest, codeBadSource,
				"Civitai ref must be a numeric version id"}
		}
		selected = parsed
	}
	modelID, aerr := civitaiModelOf(ctx, strings.TrimSpace(req.ModelRef), selected)
	if aerr != nil {
		return VersionsAnswer{}, aerr
	}
	var doc civitaiVersionsDoc
	if aerr := getJSON(ctx,
		CivitaiBase+"/api/v1/models/"+strconv.Itoa(modelID), &doc); aerr != nil {
		return VersionsAnswer{}, aerr
	}
	if doc.ID > 0 && doc.ID != modelID {
		return VersionsAnswer{}, &APIError{http.StatusBadGateway, codeSourceError,
			"Civitai answered for a different model"}
	}
	versions := make([]Version, 0, len(doc.ModelVersions))
	selectedFound := selected == 0
	for _, v := range doc.ModelVersions {
		if v.ID <= 0 {
			continue
		}
		ref := strconv.Itoa(v.ID)
		name := strings.TrimSpace(v.Name)
		if name == "" {
			name = ref
		}
		bytes := int64(0)
		for _, f := range v.Files {
			// The weights, not the config files and the preview images beside them — the same
			// rule the resolve applies when nobody named a file.
			if strings.EqualFold(f.Type, "Model") && f.SizeKB > 0 {
				bytes = int64(f.SizeKB * 1024)
				break
			}
		}
		versions = append(versions, Version{
			Ref: ref, Name: name, Bytes: bytes,
			PublishedAt: strings.TrimSpace(v.PublishedAt), UpdatedAt: strings.TrimSpace(v.UpdatedAt),
		})
		selectedFound = selectedFound || v.ID == selected
	}
	if !selectedFound {
		return VersionsAnswer{}, &APIError{http.StatusBadRequest, codeBadSource,
			"the Civitai ref does not belong to model_ref"}
	}
	return VersionsAnswer{Versions: versions, ModelRef: strconv.Itoa(modelID)}, nil
}

// civitaiModelOf settles which MODEL is being listed.
//
// 🔴 A caller that has only a version id is the normal case now, not an edge: a registered row
// records `civitai:<version>` and nothing else (SourceURL says why — the model id and its
// slug are a different number and a different string), so "the other versions of this model" can
// only start from the version. The version document knows, and it is the one the ingest already
// reads, so this costs one extra request and no second way of reading a Civitai page.
func civitaiModelOf(ctx context.Context, modelRef string, versionID int) (int, *APIError) {
	if modelRef != "" {
		id, err := strconv.Atoi(modelRef)
		if err != nil || id <= 0 {
			return 0, &APIError{http.StatusBadRequest, codeBadSource,
				"Civitai needs a numeric model_ref"}
		}
		return id, nil
	}
	if versionID <= 0 {
		return 0, &APIError{http.StatusBadRequest, codeBadSource,
			"Civitai needs a numeric model_ref"}
	}
	doc, aerr := readCivitai(ctx, versionID)
	if aerr != nil {
		return 0, aerr
	}
	if doc.ModelID <= 0 {
		return 0, &APIError{http.StatusBadGateway, codeSourceError,
			"Civitai did not say which model this version belongs to"}
	}
	return doc.ModelID, nil
}
