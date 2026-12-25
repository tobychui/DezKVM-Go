package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dezkvm-mcp/ch9329"
)

/* ---------------------------------------------------------------------------
   A remote computer
--------------------------------------------------------------------------- */

type report struct {
	kind      string // key, abs or rel
	modifiers byte
	codes     string
	x, y      int
	buttons   byte
	wheel     int8
}

type remote struct {
	mu       sync.Mutex
	reports  []report
	capsLock bool
	fail     func(r report) error
	frame    []byte
	asked    time.Time // what the last screenshot had to be newer than
}

func newRemote() *remote {
	// A white box from 960,540 to 1160,640 on black
	picture := image.NewYCbCr(image.Rect(0, 0, 1920, 1080), image.YCbCrSubsampleRatio422)
	for i := range picture.Cb {
		picture.Cb[i], picture.Cr[i] = 128, 128
	}
	for y := 540; y < 640; y++ {
		for x := 960; x < 1160; x++ {
			picture.Y[picture.YOffset(x, y)] = 255
		}
	}
	// image/jpeg only writes 4:2:0, which is fine here
	rgba := image.NewRGBA(picture.Rect)
	draw.Draw(rgba, rgba.Rect, picture, image.Point{}, draw.Src)
	var out bytes.Buffer
	jpeg.Encode(&out, rgba, &jpeg.Options{Quality: 95})
	return &remote{frame: out.Bytes()}
}

func (r *remote) Frame(ctx context.Context, after time.Time) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = after
	return r.frame, ctx.Err()
}
func (r *remote) Size() (int, int)     { return 1920, 1080 }
func (r *remote) Delay() time.Duration { return 800 * time.Millisecond }

func (r *remote) got(entry report) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, entry)
	if entry.codes == string(rune(keyCapsLock)) {
		r.capsLock = !r.capsLock
	}
	if r.fail != nil {
		return r.fail(entry)
	}
	return nil
}

func (r *remote) Info() (ch9329.Info, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return ch9329.Info{CapsLock: r.capsLock}, nil
}
func (r *remote) Keyboard(modifiers byte, codes ...byte) error {
	return r.got(report{kind: "key", modifiers: modifiers, codes: string(codes)})
}
func (r *remote) MouseAbsolute(x, y int, buttons byte) error {
	return r.got(report{kind: "abs", x: x, y: y, buttons: buttons})
}
func (r *remote) MouseRelative(dx, dy int8, buttons byte, wheel int8) error {
	return r.got(report{kind: "rel", x: int(dx), y: int(dy), buttons: buttons, wheel: wheel})
}
func (r *remote) Reset() error      { return nil }
func (r *remote) ReleaseAll() error { return r.got(report{kind: "key"}) }

func (r *remote) Record(ctx context.Context, d time.Duration) ([]int16, error) {
	return slices.Repeat([]int16{8000}, int(d.Seconds()*100)), nil
}

func (r *remote) take() []report {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := r.reports
	r.reports = nil
	return all
}

/* ---------------------------------------------------------------------------
   A client
--------------------------------------------------------------------------- */

type harness struct {
	*testing.T
	*remote
	server *Server
	url    string
	query  string
}

func newHarness(t *testing.T) *harness {
	h := &harness{T: t, remote: newRemote()}
	h.server = New(h.remote, h.remote, h.remote, "secret")
	web := httptest.NewServer(h.server.Handler())
	t.Cleanup(web.Close)
	h.url = web.URL
	return h
}

type answer struct {
	Result map[string]any
	Error  *struct{ Code int }
}

func (h *harness) post(body string, headers ...string) (int, answer) {
	h.Helper()
	req, _ := http.NewRequest("POST", h.url+Path+h.query, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		h.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out answer
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			h.Fatalf("not JSON: %s", raw)
		}
	}
	return res.StatusCode, out
}

func (h *harness) call(name, args string) (items []content, text string, failed bool) {
	h.Helper()
	_, out := h.post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`)
	if out.Error != nil {
		h.Fatalf("%s: protocol error %+v", name, out.Error)
	}
	raw, _ := json.Marshal(out.Result)
	var result struct {
		Content []content
		IsError bool
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		h.Fatal(err)
	}
	for _, item := range result.Content {
		text += item.Text
	}
	return result.Content, text, result.IsError
}

func (h *harness) mustCall(name, args string) ([]content, string) {
	h.Helper()
	items, text, failed := h.call(name, args)
	if failed {
		h.Fatalf("%s %s failed: %s", name, args, text)
	}
	return items, text
}

/* ---------------------------------------------------------------------------
   Protocol
--------------------------------------------------------------------------- */

const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

func TestAccess(t *testing.T) {
	h := newHarness(t)
	for _, test := range []struct {
		headers []string
		want    int
	}{
		{nil, 200},
		{[]string{"Origin", h.url}, 200},
		{[]string{"Authorization", "Bearer wrong"}, 401},
		{[]string{"Authorization", ""}, 401},
		{[]string{"Origin", "https://example.com"}, 403},
	} {
		if status, _ := h.post(list, test.headers...); status != test.want {
			t.Errorf("%v: status %d, want %d", test.headers, status, test.want)
		}
	}
	for path, want := range map[string]int{
		"/view": 401, "/view?token=wrong": 401, "/stream?token=wrong": 401, "/": 404, Path: 401, h.server.ViewPath(): 200,
	} {
		res, err := http.Get(h.url + path)
		if err != nil || res.StatusCode != want {
			t.Errorf("GET %s: %v, %v", path, res, err)
		}
		res.Body.Close()
	}
}

func TestStream(t *testing.T) {
	h := newHarness(t)
	res, err := http.Get(h.url + "/stream?token=secret")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	start := make([]byte, 2*len(h.frame)+100)
	if _, err := io.ReadFull(res.Body, start); err != nil || bytes.Count(start, h.frame) < 1 {
		t.Errorf("no picture in the stream: %v", err)
	}
}

func TestBothProtocols(t *testing.T) {
	h := newHarness(t)
	_, out := h.post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test"}}}`)
	if out.Result["protocolVersion"] != "2025-06-18" || out.Result["instructions"] == "" {
		t.Errorf("handshake: %v", out.Result)
	}
	if status, _ := h.post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); status != 202 {
		t.Errorf("notification: status %d", status)
	}
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	for _, method := range []string{"server/discover", "tools/list"} {
		status, out := h.post(`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":{`+meta+`}}`,
			"MCP-Protocol-Version", "2026-07-28", "Mcp-Method", method)
		if status != 200 || out.Result["resultType"] != "complete" {
			t.Errorf("%s: status %d, %v", method, status, out.Result)
		}
	}
	if _, out := h.post(`{"jsonrpc":"2.0","id":1,"method":"nonsense"}`); out.Error == nil || out.Error.Code != codeMethodNotFound {
		t.Errorf("unknown method: %+v", out)
	}
}

func TestToolDescriptions(t *testing.T) {
	for _, tool := range slices.Concat(allTools, makeRelative(allTools)) {
		var schema struct {
			Type       string
			Properties map[string]any
			Required   []string
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema.Type != "object" {
			t.Errorf("%s: %v", tool.Name, err)
		}
		for _, name := range schema.Required {
			if schema.Properties[name] == nil {
				t.Errorf("%s requires %s but does not describe it", tool.Name, name)
			}
		}
	}
	raw, _ := json.Marshal(makeRelative(allTools))
	if text := strings.ToLower(string(raw) + toRelative.Replace(instructions)); strings.Contains(text, "pixels from") || strings.Contains(text, "are pixels") || strings.Contains(text, "screenshot pixels") {
		t.Error("the relative tools still speak of pixels")
	}
	hasListen := func(s *Server) bool {
		return slices.ContainsFunc(s.tools, func(t tool) bool { return t.Name == "listen" })
	}
	r := newRemote()
	if hasListen(New(r, r, nil, "")) || !hasListen(New(r, r, r, "")) {
		t.Error("listen has to be there exactly if there is an audio device")
	}
}

/* ---------------------------------------------------------------------------
   Tools
--------------------------------------------------------------------------- */

func brightness(t *testing.T, item content, x, y int) int {
	t.Helper()
	picture, err := jpeg.Decode(bytes.NewReader(item.Data))
	if err != nil {
		t.Fatal(err)
	}
	return int(color.GrayModel.Convert(picture.At(x, y)).(color.Gray).Y)
}

func TestScreenshotAndZoom(t *testing.T) {
	h := newHarness(t)
	shot, text := h.mustCall("screenshot", `{}`)
	if !strings.Contains(text, "1280 pixels wide and 720 pixels high") {
		t.Error(text)
	}
	// The box is at 640,360 to 773,427 now
	if brightness(t, shot[0], 645, 365) < 230 || brightness(t, shot[0], 768, 422) < 230 || brightness(t, shot[0], 634, 365) > 25 || brightness(t, shot[0], 779, 422) > 25 {
		t.Error("the box is in the wrong place")
	}
	for query, args := range map[string]string{
		"":                      `{"left":640,"top":360,"right":880,"bottom":495}`,
		"?coordinates=relative": `{"left":500,"top":500,"right":687.5,"bottom":687.5}`,
	} {
		h.query = query
		zoomed, _ := h.mustCall("zoom", args)
		if brightness(t, zoomed[0], 5, 5) < 230 || brightness(t, zoomed[0], 590, 290) < 230 || brightness(t, zoomed[0], 612, 5) > 25 {
			t.Errorf("zoom %s shows the wrong area", args)
		}
	}
}

func TestScreenshotShowsTheLastAction(t *testing.T) {
	h := newHarness(t)
	h.mustCall("press_keys", `{"keys":"a"}`)
	pressed := time.Now()
	h.mustCall("screenshot", `{}`)
	want := settleTime + h.Delay()
	if wait := h.asked.Sub(pressed); wait < want-50*time.Millisecond || wait > want {
		t.Errorf("asked for a frame %s after the key press", wait)
	}
}

func TestMouse(t *testing.T) {
	const middleX, middleY = 2049, 2050 // 640.5/1280 and 360.5/720 of 4095
	click := func(button byte) []report {
		return []report{{kind: "abs", x: middleX, y: middleY, buttons: button}, {kind: "abs", x: middleX, y: middleY}}
	}
	at := report{kind: "abs", x: middleX, y: middleY}
	h := newHarness(t)
	for _, test := range []struct {
		tool, args string
		want       []report
	}{
		{"mouse_move", `{"x":0,"y":0}`, []report{{kind: "abs", x: 2, y: 3}}},
		{"mouse_move", `{"x":1279,"y":719}`, []report{{kind: "abs", x: 4093, y: 4092}}},
		{"mouse_click", `{"x":640,"y":360}`, append([]report{at}, click(1)...)},
		{"mouse_click", `{"x":640,"y":360,"button":"right"}`, append([]report{at}, click(2)...)},
		{"mouse_click", `{"x":640,"y":360,"count":2,"modifiers":"ctrl+shift"}`, slices.Concat(
			[]report{at, {kind: "key", modifiers: 3}}, click(1), click(1), []report{{kind: "key"}})},
		{"mouse_scroll", `{"x":640,"y":360,"direction":"down","amount":2,"modifiers":"ctrl"}`, []report{
			at, {kind: "key", modifiers: 1}, {kind: "rel", wheel: -1}, {kind: "rel", wheel: -1}, {kind: "key"}}},
		{"mouse_scroll", `{"x":640,"y":360,"direction":"up","amount":1}`, []report{at, {kind: "rel", wheel: 1}}},
		{"mouse_move_by", `{"dx":-25,"dy":7}`, []report{{kind: "rel", x: -8, y: 2}, {kind: "rel", x: -8, y: 2}, {kind: "rel", x: -9, y: 3}}},
		{"mouse_move_by", `{"dx":0,"dy":0,"click":"middle"}`, []report{{kind: "rel", buttons: 4}, {kind: "rel"}}},
	} {
		h.mustCall(test.tool, test.args)
		if got := h.take(); !slices.Equal(got, test.want) {
			t.Errorf("%s %s\n got %+v\nwant %+v", test.tool, test.args, got, test.want)
		}
	}

	for _, bad := range []string{`{"x":1280,"y":5}`, `{"x":-1,"y":5}`, `{"x":5}`, `{}`, `{"x":5,"y":5,"button":"side"}`, `{"x":5,"y":5,"clicks":2}`, `{"x":5,"y":5,"count":9}`, `{"x":5,"y":5,"modifiers":"a"}`} {
		if _, _, failed := h.call("mouse_click", bad); !failed || len(h.take()) > 0 {
			t.Errorf("mouse_click accepts %s", bad)
		}
	}
}

func TestRelativeCoordinates(t *testing.T) {
	h := newHarness(t)
	h.query = "?coordinates=relative"
	for args, want := range map[string]report{
		`{"x":0,"y":0}`:       {kind: "abs"},
		`{"x":500,"y":250}`:   {kind: "abs", x: 2048, y: 1024},
		`{"x":1000,"y":1000}`: {kind: "abs", x: 4095, y: 4095},
	} {
		h.mustCall("mouse_move", args)
		if got := h.take(); len(got) != 1 || got[0] != want {
			t.Errorf("%s became %+v", args, got)
		}
	}
	if _, text := h.mustCall("screenshot", `{}`); strings.Contains(text, "pixel") {
		t.Error(text)
	}
	h.query = "?coordinates=relativ"
	if status, _ := h.post(list); status != http.StatusBadRequest {
		t.Errorf("a typo in the address gives status %d", status)
	}
}

func TestDrag(t *testing.T) {
	h := newHarness(t)
	h.mustCall("mouse_drag", `{"from_x":0,"from_y":0,"to_x":640,"to_y":360,"modifiers":"ctrl"}`)
	got := h.take()
	last := len(got) - 1
	if got[0].buttons != 0 || got[1].modifiers != leftCtrl || got[2].buttons != 1 || got[2].x != got[0].x {
		t.Errorf("starts with %+v", got[:3])
	}
	for i := 3; i < last-1; i++ {
		if got[i].buttons != 1 || got[i].x < got[i-1].x {
			t.Errorf("step %d: %+v after %+v", i, got[i], got[i-1])
		}
	}
	if drop := got[last-1]; drop.buttons != 0 || drop.x != 2049 || got[last] != (report{kind: "key"}) {
		t.Errorf("ends with %+v", got[last-2:])
	}
}

func TestKeyboard(t *testing.T) {
	h := newHarness(t)
	h.capsLock = true
	_, text := h.mustCall("type_text", `{"text":"aB\r\n~"}`)
	want := []report{
		{kind: "key", codes: "\x39"}, {kind: "key"},
		{kind: "key", codes: "\x04"}, {kind: "key"},
		{kind: "key", modifiers: 2}, {kind: "key", modifiers: 2, codes: "\x05"}, {kind: "key"},
		{kind: "key", codes: "\x28"}, {kind: "key"},
		{kind: "key", modifiers: 2}, {kind: "key", modifiers: 2, codes: "\x35"}, {kind: "key"},
	}
	if got := h.take(); !slices.Equal(got, want) || !strings.Contains(text, "Typed 4 characters. Caps Lock was on") {
		t.Errorf("%s\n got %+v\nwant %+v", text, got, want)
	}

	if _, text, failed := h.call("type_text", `{"text":"rm -rf /tmp/ü"}`); !failed || len(h.take()) > 0 {
		t.Errorf("typed a part of the text: %s", text)
	}
	h.mustCall("press_keys", `{"keys":"ctrl+alt+Delete","repeat":2}`)
	if got := h.take(); len(got) != 6 || got[1] != (report{kind: "key", modifiers: 5, codes: "\x4c"}) {
		t.Errorf("ctrl+alt+delete became %+v", got)
	}
}

func TestCombinations(t *testing.T) {
	for combination, want := range map[string]keys{
		"a": {0, []byte{4}}, "win+r": {8, []byte{0x15}}, "cmd+space": {8, []byte{0x2C}}, "ctrl++": {3, []byte{0x2E}},
		"+": {2, []byte{0x2E}}, "Page_Up": {0, []byte{0x4B}}, "f12": {0, []byte{0x45}}, "F13": {0, []byte{0x68}},
		"shift": {2, nil}, "ctrl+shift+esc": {3, []byte{0x29}}, "numpad7": {0, []byte{0x5F}}, "?": {2, []byte{0x38}}, "altgr+e": {0x40, []byte{8}},
	} {
		if got, err := parseCombination(combination); err != nil || got.modifiers != want.modifiers || !slices.Equal(got.codes, want.codes) {
			t.Errorf("%s: %+v, %v", combination, got, err)
		}
	}
	for _, bad := range []string{"", "ctrl+", "hyper+a", "a+b+c+d+e+f+g"} {
		if got, err := parseCombination(bad); err == nil {
			t.Errorf("%q became %+v", bad, got)
		}
	}
}

func TestListen(t *testing.T) {
	h := newHarness(t)
	items, text := h.mustCall("listen", `{"seconds":1}`)
	if items[0].Type != "audio" || !bytes.HasPrefix(items[0].Data, []byte("RIFF")) || !strings.Contains(text, "-12 dBFS") {
		t.Errorf("%s %s", items[0].Type, text)
	}
}

func TestReleasesAfterAnError(t *testing.T) {
	h := newHarness(t)
	h.fail = func(r report) error {
		if r.codes != "" || r.buttons != 0 {
			return errors.New("broken")
		}
		return nil
	}
	for tool, args := range map[string]string{"press_keys": `{"keys":"ctrl+c"}`, "mouse_click": `{"x":5,"y":5,"modifiers":"alt"}`, "mouse_drag": `{"from_x":5,"from_y":5,"to_x":9,"to_y":9}`} {
		if _, _, failed := h.call(tool, args); !failed {
			t.Errorf("%s hides the error", tool)
		}
		if got := h.take(); got[len(got)-1].buttons != 0 || got[len(got)-1].modifiers != 0 || got[len(got)-1].codes != "" {
			t.Errorf("%s ends with %+v", tool, got[len(got)-1])
		}
	}
}

func TestCloseInterruptsAndReleases(t *testing.T) {
	h := newHarness(t)
	result := make(chan string)
	go func() {
		_, text, _ := h.call("press_keys", `{"keys":"w","hold_ms":10000}`)
		result <- text
	}()
	for len(h.server.busy) == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	start := time.Now()
	h.server.Close()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("took %s", elapsed)
	}
	if text := <-result; !strings.Contains(text, "closed dezkvm-mcp") {
		t.Error(text)
	}
	if got := h.take(); got[len(got)-1] != (report{kind: "key"}) {
		t.Errorf("ends with %+v", got)
	}
	if _, text, failed := h.call("press_keys", `{"keys":"w"}`); !failed || len(h.take()) > 0 {
		t.Errorf("still works after closing: %s", text)
	}
}
