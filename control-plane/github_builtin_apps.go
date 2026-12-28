// github_builtin_apps.go — which GitHub app a tenant's "connect with OAuth" button
// talks to (issue #1667, ADR 0052 amendment).
//
// A tenant picks one of four sources: none, the built-in OAuth App, the built-in GitHub
// App, or its own client_id. The built-in apps exist so that a personal install has a
// working button without anyone registering an app first. They are safe to compile in
// because the device flow authenticates with the client_id alone: there is no secret to
// leak, and the token goes to the member's own workspace, never to the app's owner.
//
// The choice is a tenant row and is shown on the tenant settings screen, including the
// default a tenant without a row gets — so "which app am I sent to" is still answered in
// one place (ADR 0052 decision 2), it just has more than one possible answer.
package main

import (
	"context"
	"strings"

	"github.com/k-k1/agent-fleet/control-plane/internal/githubapp"
)

// The built-in apps' public identifiers. A build that leaves them empty (a fork, a dev
// build) offers no built-in source at all. They can be overridden at link time with
// -ldflags "-X main.builtinGitHubOAuthClientID=…" without editing this file.
var (
	// The project's OAuth App (Device flow on). Measured: a nonexistent scope answers
	// invalid_scope, so the probe classifies it as an OAuth App. The allow marker is there
	// because gitleaks' generic-api-key rule reads "Auth" in the name as a credential
	// keyword; a client_id is public.
	builtinGitHubOAuthClientID = "Ov23liJpLp15wcnFMDnV" // gitleaks:allow
	// The project's GitHub App (Device flow on, installable by any account). Measured: a
	// nonexistent scope still yields a device code, so the probe classifies it as a GitHub App.
	builtinGitHubAppClientID = "Iv23liEMe78j1i77oAme"
	// builtinGitHubAppSlug is the GitHub App's URL name. GitHub exposes no way to learn it
	// from a client_id, and the install link is built from it.
	builtinGitHubAppSlug = "agent-fleet-git"
)

// githubBuiltinAvailable reports whether this binary carries the given built-in app and
// the operator has not switched the built-in apps off.
func (m *manager) githubBuiltinAvailable(source string) bool {
	if m.githubBuiltinOff {
		return false
	}
	switch source {
	case githubapp.SourceBuiltinOAuth:
		return builtinGitHubOAuthClientID != ""
	case githubapp.SourceBuiltinApp:
		return builtinGitHubAppClientID != "" && builtinGitHubAppSlug != ""
	}
	return false
}

// githubOAuthApp resolves a tenant's GitHub app. ok is false when there is nothing to
// connect through — no row and no default, "none", a custom row with no client_id, or a
// built-in source this binary or the operator does not offer — and app still carries the
// Source so the settings screen can say which of those it is.
//
// The default for a tenant with no row is the built-in OAuth App, for the deployment's
// default tenant only: that tenant is the whole deployment on native / compose, where the
// person installing is the person connecting. Any other tenant was created by somebody
// who can choose for it.
func (m *manager) githubOAuthApp(ctx context.Context, tenantID string) (githubapp.App, bool, error) {
	if tenantID == "" {
		return githubapp.App{}, false, nil
	}
	row, found, err := m.store.GetTenantGitOAuth(ctx, tenantID, gitOAuthGitHub)
	if err != nil {
		return githubapp.App{}, false, err
	}
	if !found {
		if tenantID != m.defaultTenantID {
			return githubapp.App{Source: githubapp.SourceNone, Default: true}, false, nil
		}
		app := builtinGitHubApp(githubapp.SourceBuiltinOAuth)
		app.Default = true
		return app, m.githubBuiltinAvailable(githubapp.SourceBuiltinOAuth), nil
	}
	switch row.Source {
	case githubapp.SourceNone:
		return githubapp.App{Source: githubapp.SourceNone}, false, nil
	case githubapp.SourceBuiltinOAuth, githubapp.SourceBuiltinApp:
		return builtinGitHubApp(row.Source), m.githubBuiltinAvailable(row.Source), nil
	}
	// custom, and "" for a row written before the column existed.
	app := githubapp.App{
		Source: githubapp.SourceCustom, ClientID: strings.TrimSpace(row.ClientID),
		Type: row.AppType, TypeBy: row.AppTypeBy, InstallURL: githubapp.InstallURL(row.InstallURL),
	}
	return app, app.ClientID != "", nil
}

func builtinGitHubApp(source string) githubapp.App {
	if source == githubapp.SourceBuiltinApp {
		return githubapp.App{
			Source: source, ClientID: builtinGitHubAppClientID, Type: githubapp.TypeGitHubApp,
			InstallURL: githubapp.InstallURL("https://github.com/apps/" + builtinGitHubAppSlug),
		}
	}
	return githubapp.App{Source: source, ClientID: builtinGitHubOAuthClientID, Type: githubapp.TypeOAuthApp}
}
