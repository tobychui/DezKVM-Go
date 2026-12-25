package mcp

/*
	A page to watch the agent with. The capture card can only be used by one
	program at a time, so the DezKVM page in the browser stays dark meanwhile.
*/

import (
	"fmt"
	"net/http"
	"net/url"
	"time"
)

const viewPage = `<!DOCTYPE html>
<html lang="en">
<meta charset="utf-8">
<title>DezKVM agent view</title>
<style>
	body { margin: 0; height: 100vh; display: flex; background: #111; color: #aaa; font: 15px system-ui, sans-serif; }
	img { margin: auto; max-width: 100vw; max-height: 100vh; }
</style>
<img src="/stream?token=%s" alt="No picture. Is dezkvm-mcp still running? Reload this page to try again.">
</html>
`

// ViewPath returns the address of the page for watching, relative to the server.
func (s *Server) ViewPath() string { return "/view?token=" + url.QueryEscape(s.token) }

func (s *Server) serveViewPage(w http.ResponseWriter, req *http.Request) {
	if !s.isToken(req.URL.Query().Get("token")) {
		http.Error(w, "Open the address dezkvm-mcp shows in its terminal window.", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	fmt.Fprintf(w, viewPage, url.QueryEscape(s.token))
}

// serveStream sends the frames one after another, each replacing the last.
func (s *Server) serveStream(w http.ResponseWriter, req *http.Request) {
	if !s.isToken(req.URL.Query().Get("token")) {
		http.Error(w, "wrong token", http.StatusUnauthorized)
		return
	}
	const boundary = "frame"
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+boundary)
	w.Header().Set("Cache-Control", "no-store")
	for last := time.Now().Add(-frameAge); ; {
		if s.access.Err() != nil {
			return
		}
		frame, err := s.screen.Frame(req.Context(), last)
		if req.Context().Err() != nil {
			return
		}
		if err != nil { // the card is gone, it may come back
			if sleep(req.Context(), time.Second) != nil {
				return
			}
			continue
		}
		last = time.Now()
		if _, err := fmt.Fprintf(w, "--%s\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n%s\r\n", boundary, len(frame), frame); err != nil {
			return
		}
		if http.NewResponseController(w).Flush() != nil {
			return
		}
	}
}
