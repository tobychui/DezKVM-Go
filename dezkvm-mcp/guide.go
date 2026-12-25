package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const serverName = "dezkvm" // what the agent's own settings call this server

// baseURL is where a client on this computer, or on another one if the user
// opened the server to the network, finds it.
func baseURL(address net.Addr) string {
	host, port, err := net.SplitHostPort(address.String())
	if err != nil {
		return "http://" + address.String()
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "THIS-COMPUTERS-ADDRESS"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// guide explains how to connect the common agents.
func guide(base, path, token string) string {
	// Claude and GPT models point at pixels. Local ones tend to use positions
	// from 0 to 1000 whatever they are told, see mcp/relative.go.
	pixels := base + path
	relative := pixels + "?coordinates=relative"
	authorization := "Bearer " + token

	entry := map[string]any{"url": relative, "headers": map[string]string{"Authorization": authorization}}
	lmStudio, _ := json.MarshalIndent(map[string]any{"mcpServers": map[string]any{serverName: entry}}, "  ", "  ")
	compact, _ := json.Marshal(entry)
	link := "lmstudio://add_mcp?name=" + serverName + "&config=" + url.QueryEscape(base64.StdEncoding.EncodeToString(compact))

	return strings.NewReplacer(
		"{lmstudio}", string(lmStudio), "{link}", link, "{name}", serverName,
		"{pixels}", pixels, "{relative}", relative, "{authorization}", authorization, "{token}", token,
	).Replace(fmt.Sprint(`
LM Studio
  Open the Program tab, choose Install > Edit mcp.json and add:

  {lmstudio}

  Or open this link: {link}
  Load a model that supports both tool use and images, set its context length to
  16000 or more, and turn {name} on in the chat.
  Up to version 0.4.32 the chat of LM Studio does not show the model any pictures,
  so it makes up what is on the screen. The README has a way around that.

Claude Code
  claude mcp add --transport http --scope user {name} "{pixels}" --header "Authorization: {authorization}"

Codex
  Add this at the end of .codex/config.toml in your home folder:

  [mcp_servers.{name}]
  url = "{pixels}"
  http_headers = { "Authorization" = "{authorization}" }

Anything else that supports MCP over Streamable HTTP
  Address  {pixels}
           {relative}  (for local models)
  Header   Authorization: {authorization}

Then ask your agent something like:
  Use {name} to take a screenshot of the remote computer and tell me what you see.
`))
}
