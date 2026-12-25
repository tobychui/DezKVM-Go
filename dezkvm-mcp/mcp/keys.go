package mcp

/*
	Translates key names and characters into USB usage IDs. Characters assume that
	the remote computer uses a US keyboard layout.
*/

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// keys are held down together. A modifier is a bit in a byte of its own, all
// other keys have a usage ID.
type keys struct {
	modifiers byte
	codes     []byte
}

/* Modifier bits */
const (
	leftCtrl = 1 << iota
	leftShift
	leftAlt
	leftGUI
	rightCtrl
	rightShift
	rightAlt
	rightGUI
)

const (
	keyEnter    = 0x28
	keyTab      = 0x2B
	keySpace    = 0x2C
	keyCapsLock = 0x39
)

var modifierNames = map[string]byte{
	"ctrl": leftCtrl, "control": leftCtrl, "lctrl": leftCtrl, "leftctrl": leftCtrl, "rctrl": rightCtrl, "rightctrl": rightCtrl,
	"shift": leftShift, "lshift": leftShift, "leftshift": leftShift, "rshift": rightShift, "rightshift": rightShift,
	"alt": leftAlt, "option": leftAlt, "opt": leftAlt, "lalt": leftAlt, "leftalt": leftAlt,
	"ralt": rightAlt, "rightalt": rightAlt, "altgr": rightAlt,
	"win": leftGUI, "windows": leftGUI, "super": leftGUI, "meta": leftGUI, "gui": leftGUI, "lwin": leftGUI,
	"cmd": leftGUI, "command": leftGUI, "rwin": rightGUI, "rcmd": rightGUI,
}

var keyNames = map[string]byte{
	"enter": keyEnter, "return": keyEnter, "esc": 0x29, "escape": 0x29, "backspace": 0x2A,
	"tab": keyTab, "space": keySpace, "spacebar": keySpace, "capslock": keyCapsLock,
	"printscreen": 0x46, "prtsc": 0x46, "sysrq": 0x46, "scrolllock": 0x47, "pause": 0x48, "break": 0x48,
	"insert": 0x49, "ins": 0x49, "home": 0x4A, "pageup": 0x4B, "pgup": 0x4B,
	"delete": 0x4C, "del": 0x4C, "end": 0x4D, "pagedown": 0x4E, "pgdn": 0x4E, "pgdown": 0x4E,
	"right": 0x4F, "left": 0x50, "down": 0x51, "up": 0x52,
	"arrowright": 0x4F, "arrowleft": 0x50, "arrowdown": 0x51, "arrowup": 0x52,
	"numlock": 0x53, "numpaddivide": 0x54, "numpadmultiply": 0x55, "numpadsubtract": 0x56,
	"numpadplus": 0x57, "numpadminus": 0x56,
	"numpadadd": 0x57, "numpadenter": 0x58, "numpad0": 0x62, "numpaddecimal": 0x63,
	"menu": 0x65, "contextmenu": 0x65, "apps": 0x65,
}

// stroke is a key that may need Shift to produce the wanted character.
type stroke struct {
	code  byte
	shift bool
}

var characters = map[rune]stroke{' ': {code: keySpace}, '\n': {code: keyEnter}, '\t': {code: keyTab}}

func init() {
	for i := range 26 {
		characters[rune('a'+i)] = stroke{code: 0x04 + byte(i)}
		characters[rune('A'+i)] = stroke{code: 0x04 + byte(i), shift: true}
	}

	const plain = "1234567890-=[]\\;'`,./"
	const shifted = "!@#$%^&*()_+{}|:\"~<>?"
	codes := []byte{0x1E, 0x1F, 0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x2D, 0x2E, 0x2F, 0x30, 0x31, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38}
	for i, code := range codes {
		characters[rune(plain[i])] = stroke{code: code}
		characters[rune(shifted[i])] = stroke{code: code, shift: true}
	}

	for i := range 12 {
		keyNames[fmt.Sprintf("f%d", i+1)] = 0x3A + byte(i)
		keyNames[fmt.Sprintf("f%d", i+13)] = 0x68 + byte(i)
	}
	for i := range 9 {
		keyNames[fmt.Sprintf("numpad%d", i+1)] = 0x59 + byte(i)
	}
	keyNames["minus"] = characters['-'].code
}

// parseText turns text into key strokes. It refuses text it cannot type in
// full: leaving characters out could turn a shell command into another one.
func parseText(text string) ([]stroke, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")

	strokes := make([]stroke, 0, len(text))
	var unsupported []string
	for _, char := range text {
		s, ok := characters[char]
		if !ok {
			if quoted := fmt.Sprintf("%q", char); !slices.Contains(unsupported, quoted) {
				unsupported = append(unsupported, quoted)
			}
			continue
		}
		strokes = append(strokes, s)
	}
	if len(unsupported) > 0 {
		return nil, fmt.Errorf("nothing was typed: a US keyboard has no key for %s", strings.Join(unsupported, ", "))
	}
	return strokes, nil
}

// parseCombination reads something like "ctrl+alt+delete".
func parseCombination(combination string) (held keys, err error) {
	combination = strings.TrimSpace(combination)
	if combination == "+" || strings.HasSuffix(combination, "++") {
		// The plus key itself, as in "ctrl++"
		combination = strings.TrimSuffix(combination, "+") + "plus"
	}

	add := func(code byte) {
		if !slices.Contains(held.codes, code) {
			held.codes = append(held.codes, code)
		}
	}
	for _, part := range strings.Split(combination, "+") {
		part = strings.ToLower(strings.TrimSpace(part))
		// Accept Page_Up, page-up and "page up" alike
		name := strings.NewReplacer("_", "", "-", "", " ", "").Replace(part)
		if name == "plus" {
			part = "+"
		}
		if utf8.RuneCountInString(part) == 1 {
			char, _ := utf8.DecodeRuneInString(part)
			s, ok := characters[char]
			if !ok {
				return keys{}, fmt.Errorf("a US keyboard has no key for %q", part)
			}
			if s.shift {
				held.modifiers |= leftShift
			}
			add(s.code)
		} else if bit, ok := modifierNames[name]; ok {
			held.modifiers |= bit
		} else if code, ok := keyNames[name]; ok {
			add(code)
		} else {
			return keys{}, fmt.Errorf("unknown key %q in %q. Join key names with +, for example ctrl+alt+delete, win+r, f2 or down", part, combination)
		}
	}
	if len(held.codes) > 6 {
		return keys{}, fmt.Errorf("%q holds more than 6 keys at once, which a USB keyboard cannot report", combination)
	}
	return held, nil
}

// parseModifiers is parseCombination for keys held while using the mouse.
func parseModifiers(combination string) (modifiers byte, err error) {
	if strings.TrimSpace(combination) == "" {
		return 0, nil
	}
	for _, part := range strings.Split(combination, "+") {
		bit, ok := modifierNames[strings.ToLower(strings.TrimSpace(part))]
		if !ok {
			return 0, fmt.Errorf("%q is not a modifier key, use ctrl, shift, alt or win", part)
		}
		modifiers |= bit
	}
	return modifiers, nil
}
