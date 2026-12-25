// Package mcpbridge is `dalcy-ui mcp`: the stdio MCP server that Claude starts inside its sandbox. It offers dalcy-ui's
// tools and forwards each call to the server's /agent/ routes with the session's bearer token. It reads no files.
package mcpbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// tools are the tools Claude sees, as mcp__dalcy__<name>.
var tools = json.RawMessage(`[{"name":"preview","description":"Queue a full preview of the current project revision in Result.",` +
	`"inputSchema":{"type":"object","required":["revision"],"properties":{"revision":{"type":"string"}}}},` +
	`{"name": "get_selection", "description": "Return what the user has selected in the ` +
	`dalcy-ui timeline.", "inputSchema": {"type": "object", "properties": {}}}, {"name": "propose_plan", ` +
	`"description": "Ask the user to prepare a review plan with dalcy ops at the selection's revision; see the dalcy project guide for ops and ` +
	`effects. Times like 84f or 3.5s are program times at each step. After the user approves, dalcy-ui checks the edits and creates a review card. ` +
	`Only the user can Apply that card to change the project. For a detector mosaic, include one omission for each ` +
	`analyzed clip/range you cannot safely cover; use its matte_file and exact clip path, with a clear reason. ` +
	`Name frames of a clip that no matte covers with an empty matte_file. ` +
	`", "inputSchema": {"type": "object", "required": ["revision"], ` +
	`"properties": {"revision": {"type": "string"}, "ops": {"type": "array", "items": {"type": "object"}}, ` +
	`"edited_file":{"type":"boolean","description":"Plan your edited copy of the project file instead of ops, for a change that no op ` +
	`makes, such as a title. Give no ops then"},` +
	`"replace":{"type":"boolean","description":"Let a layer.add with the id of a layer in the project take its place"},` +
	`"another_subject":{"type":"array","items":{"type":"string"},"description":"Ids of applied mosaic layers over the same clip ` +
	`that stay because they cover a different subject"},` +
	`"asked_block_size":{"type":"number","description":"Mosaic block size in pixels, only if the user asked for one"},` +
	`"omissions":{"type":"array","items":{"type":"object","required":["matte_file","clip","reason"],` +
	`"properties":{"matte_file":{"type":"string"},"source":{"type":"string"},"clip":{"type":"string"},"from_frame":{"type":"integer"},` +
	`"to_frame":{"type":"integer"},"reason":{"type":"string"}}}}}}}, ` +
	`{"name":"tighten", "description":"Find filler words and long silences in one clip and propose cuts for review. ` +
	`Use the clip ID and project revision from get_selection. Tell the user if the result says silence-only.", ` +
	`"inputSchema":{"type":"object", "required":["revision","clip","language"], "properties":{` +
	`"revision":{"type":"string"},"clip":{"type":"string"},"language":{"type":"string"}}}},` +
	`{"name":"detect_objects","description":"Analyze a project-relative video file at source-relative times for selected object classes using the configured local detector. ` +
	`Set classes as name:id pairs for the model, such as person:0,car:2. Returns sampled detections, heuristic track IDs, candidate ranges with no selected-class detections and visible coverage warnings. ` +
	`Set matte=true to write a padded rectangle matte for mosaic masking; it does not segment objects and leaves missing or long-gap frames uncovered. ` +
	`For a pixelated mosaic, use Dalcy's mosaic effect with this matte; do not substitute blur. ` +
	`Use candidate ranges as suggestions, then use propose_plan to show an edit for user review. Only the user applies it.",` +
	`"inputSchema":{"type":"object","required":["revision","file","from","to"],"properties":{"revision":{"type":"string"},` +
	`"file":{"type":"string","description":"Media path relative to the opened project folder"},"classes":{"type":"string","description":"Comma-separated model labels and class IDs, for example person:0,car:2"},` +
	`"from":{"type":"number","description":"Source time in seconds"},"to":{"type":"number","description":"Source time in seconds"},"every":{"type":"number","minimum":0.2,"maximum":60,"default":2,"description":"Sample spacing in seconds; use 0.5 when broader object coverage is needed"},` +
	`"confidence":{"type":"number","minimum":0,"maximum":1,"default":0.4,"description":"Minimum detector confidence; lower values can find more objects but may add false positives"},` +
	`"min":{"type":"number","description":"Minimum candidate span in seconds; default 10"},"matte":{"type":"boolean","description":"Also write an analysis-only moving box matte for review"},` +
	`"matte_padding":{"type":"number","description":"Box expansion fraction from 0 to 1; default 0.5"}}}}]`)

// request is a JSON-RPC request; encoding/json matches the lower-case keys to these names.
type request struct {
	ID     json.RawMessage
	Method string
	Params struct {
		ProtocolVersion, Name string
		Arguments             json.RawMessage
	}
}

// Serve answers JSON-RPC lines from in on out until in ends. addr and token come from the environment Claude's MCP
// configuration sets.
func Serve(ctx context.Context, in io.Reader, out io.Writer, addr, token string) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 1<<20)
	enc := json.NewEncoder(out)
	for sc.Scan() {
		var req request
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil || req.ID == nil {
			continue // a notification needs no answer
		}
		resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "initialize":
			resp["result"] = map[string]any{"protocolVersion": req.Params.ProtocolVersion,
				"capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo":   map[string]any{"name": "dalcy-ui", "version": "0"}}
		case "tools/list":
			resp["result"] = map[string]any{"tools": tools}
		case "tools/call":
			text, err := call(ctx, addr, token, req.Params.Name, req.Params.Arguments)
			if err != nil {
				text = err.Error()
			}
			resp["result"] = map[string]any{"content": []map[string]any{{"type": "text", "text": text}},
				"isError": err != nil}
		case "ping":
			resp["result"] = map[string]any{}
		default:
			resp["error"] = map[string]any{"code": -32601, "message": "unknown method " + req.Method}
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

// call forwards one tool call to /agent/tool/<name> and returns the text the server answered.
func call(ctx context.Context, addr, token, name string, args json.RawMessage) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/agent/tool/"+name,
		bytes.NewReader(args))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("dalcy-ui is not reachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("dalcy-ui refused %s: %s", name, bytes.TrimSpace(b))
	}
	return string(b), err
}
