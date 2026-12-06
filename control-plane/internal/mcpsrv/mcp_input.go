package mcpsrv

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// mcpInputBody is the body of send_to_session's POST to the Agent's /mcp-input (#2542).
//
// The origin is read from the authenticated principal that dispatchTraced put on ctx, never from
// the tool's arguments, and a call with no principal on ctx is refused: the Agent wraps the
// prompt in an envelope naming the connection, and a send that could drop it would be
// indistinguishable from the member's own typing. The route itself is the other half: the Agent's
// /input, which the Console reaches through the CP, never builds this envelope.
//
// connection is the OAuth grant id or PAT id, via the name the member gave the connection, and
// impl the client's own clientInfo name, which is informational. The prompt text is not logged
// anywhere on this side.
func mcpInputBody(ctx context.Context, prompt string) ([]byte, error) {
	o, err := mcpOriginFields(ctx, "send_to_session")
	if err != nil {
		return nil, err
	}
	o["prompt"] = prompt
	return json.Marshal(o)
}

// mcpOriginFields is the origin the Agent builds its envelope from, read from the authenticated
// principal on ctx (see mcpInputBody). tool names the caller in the refusal.
func mcpOriginFields(ctx context.Context, tool string) (map[string]any, error) {
	ci := mcpCallFrom(ctx)
	if ci.patID == "" {
		return nil, errors.New(tool + " needs an authenticated connection")
	}
	return map[string]any{
		"connection": ci.patID,
		"via":        ci.principalName,
		"impl":       ci.impl,
	}, nil
}

// createSessionBody is create_session's POST body for the Agent's /sessions-mcp (#3027): the
// create fields plus the origin its initial_prompt is wrapped with. The route, not the Console's
// /sessions, is what makes the Agent build the envelope, so a create cannot omit it.
func createSessionBody(ctx context.Context, fields map[string]any) ([]byte, error) {
	o, err := mcpOriginFields(ctx, "create_session")
	if err != nil {
		return nil, err
	}
	for k, v := range o {
		fields[k] = v
	}
	return json.Marshal(fields)
}

// createSpaceArg reads create_session's `space` and refuses, before any call to the Workspace,
// what would otherwise start the child somewhere else than asked: tools/call validates argument
// names only, so a non-string or whitespace-only value would read as "no space" and launch in
// home. Absent, null and "" mean no space, as for every other optional string argument. A space
// replaces dir (the Agent's validateSpace), so it is refused beside dir or worktree=true.
func createSpaceArg(args map[string]any) (string, error) {
	raw, present := args["space"]
	if !present || raw == nil {
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", errors.New("space must be a string: the folder name of an existing space")
	}
	if s == "" {
		return "", nil
	}
	folder := strings.TrimSpace(s)
	if folder == "" {
		return "", errors.New("space must be the folder name of an existing space, not blank")
	}
	if strings.TrimSpace(argStr(args, "dir")) != "" || argBool(args, "worktree") {
		return "", errors.New("space cannot be combined with dir or worktree: a space is its own working directory, not a git working copy")
	}
	return folder, nil
}
