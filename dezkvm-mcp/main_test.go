package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestChoose(t *testing.T) {
	kvm := option{"kvm", "USB Video", true}
	webcam := option{"cam", "Webcam", false}
	second := option{"kvm2", "USB Video", true}
	for name, test := range map[string]struct {
		options    []option
		remembered string
		ask        bool
		optional   bool
		nobody     bool
		answers    string
		broken     map[string]int // how often a device fails before it works
		want       string         // empty for an error
		prompts    int
	}{
		"first run, Enter":             {options: []option{webcam, kvm}, ask: true, answers: "\n", want: "kvm", prompts: 1},
		"first run, another one":       {options: []option{webcam, kvm}, ask: true, answers: "9\nx\n1\n", want: "cam", prompts: 3},
		"remembered":                   {options: []option{webcam, kvm}, remembered: "cam", want: "cam"},
		"remembered one is gone":       {options: []option{webcam, kvm}, remembered: "old", want: "kvm"},
		"two candidates":               {options: []option{kvm, second}, answers: "2\n", want: "kvm2", prompts: 1},
		"in use, then freed":           {options: []option{kvm}, answers: "\n\n", broken: map[string]int{"kvm": 2}, want: "kvm", prompts: 2},
		"nobody there":                 {options: []option{webcam, kvm}, nobody: true, ask: true, want: "kvm"},
		"nobody there, unclear":        {options: []option{webcam}, nobody: true, ask: true},
		"nobody there, broken":         {options: []option{kvm}, nobody: true, broken: map[string]int{"kvm": 1}},
		"answers end":                  {options: []option{webcam, kvm}, ask: true, want: "kvm", prompts: 1},
		"nothing to choose from":       {answers: "\n\n", prompts: 3},
		"optional, declined":           {options: []option{kvm}, optional: true, ask: true, answers: "2\n", want: noAudio, prompts: 1},
		"optional, declined last time": {options: []option{kvm}, optional: true, remembered: noAudio, want: noAudio},
		"optional, nothing there":      {optional: true, want: noAudio},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			term := &terminal{in: bufio.NewReader(strings.NewReader(test.answers)), out: &out, interactive: !test.nobody}
			got, err := term.choose(part{
				name: "Video", question: "Which one?", hint: "Check the cable.", optional: test.optional,
				list: func() ([]option, error) { return append([]option(nil), test.options...), nil },
				try: func(id string) (string, error) {
					if test.broken[id] > 0 {
						test.broken[id]--
						return "", errors.New("it is in use")
					}
					return "OK", nil
				},
			}, test.remembered, test.ask)
			if got != test.want || (err == nil) != (test.want != "") {
				t.Errorf("chose %q, %v", got, err)
			}
			if prompts := len(regexp.MustCompile(`Number, or|or another number`).FindAllString(out.String(), -1)); prompts != test.prompts {
				t.Errorf("%d prompts, want %d:\n%s", prompts, test.prompts, &out)
			}
		})
	}
}

func TestConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "config.json")
	first, err := loadConfig(path)
	if err != nil || first.Token == "" {
		t.Fatalf("%+v, %v", first, err)
	}
	first.Serial = "COM3"
	if err := first.save(path); err != nil {
		t.Fatal(err)
	}
	if again, err := loadConfig(path); err != nil || again != first {
		t.Errorf("%+v became %+v, %v", first, again, err)
	}
}

func TestGuide(t *testing.T) {
	base := baseURL(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9329})
	text := guide(base, "/mcp", "TOKEN")
	if strings.ContainsAny(regexp.MustCompile(`(?s)\{\s.*?\n  \}|\{ .*? \}`).ReplaceAllString(text, ""), "{}") {
		t.Errorf("something was not filled in:\n%s", text)
	}

	type entry struct {
		URL     string
		Headers map[string]string
	}
	check := func(name string, got entry) {
		if got.URL != "http://127.0.0.1:9329/mcp?coordinates=relative" || got.Headers["Authorization"] != "Bearer TOKEN" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	var file struct{ McpServers map[string]entry }
	block := text[strings.Index(text, "{") : strings.Index(text, "\n  }\n")+4]
	if err := json.Unmarshal([]byte(block), &file); err != nil {
		t.Errorf("mcp.json: %v\n%s", err, block)
	}
	check("mcp.json", file.McpServers[serverName])

	link, err := url.Parse(regexp.MustCompile(`lmstudio://\S+`).FindString(text))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(link.Query().Get("config"))
	var linked entry
	if err := json.Unmarshal(raw, &linked); err != nil {
		t.Errorf("link: %v, %s", err, raw)
	}
	check("link", linked)

	if got := baseURL(&net.TCPAddr{IP: net.IPv4zero, Port: 80}); got != "http://THIS-COMPUTERS-ADDRESS:80" {
		t.Error(got)
	}
}
