package mcp

/*
	Many open models with vision, Gemma for one, were trained to give positions
	as 0 to 1000 across the image, whatever its size. They do so even when told
	to use pixels, and every click lands in the wrong place. A client that
	connects to /mcp?coordinates=relative gets tools that speak that language.
*/

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

const relativeSize = 1000

type relativeKey struct{}

// withCoordinates applies the coordinates parameter of the endpoint address.
func withCoordinates(ctx context.Context, query url.Values) (context.Context, error) {
	switch value := query.Get("coordinates"); value {
	case "", "pixels":
		return ctx, nil
	case "relative":
		return context.WithValue(ctx, relativeKey{}, true), nil
	default:
		return ctx, fmt.Errorf("unknown coordinates %q in the address, use pixels or relative", value)
	}
}

func isRelative(ctx context.Context) bool {
	return ctx.Value(relativeKey{}) != nil
}

// toRelative rewrites everything the model reads about coordinates.
var toRelative = strings.NewReplacer(
	"Coordinates are pixels in the latest screenshot, with 0,0 in the top left corner.",
	"Coordinates go from 0 to 1000 in both directions, whatever the size of the screen: 0,0 is the top left corner and 1000,1000 the bottom right corner.",

	"are pixels in this image",
	"go from 0,0 in the top left corner of this image to 1000,1000 in the bottom right corner",

	"The area is given in screenshot pixels. Keep using screenshot pixels for clicks, not pixels of the zoomed image.",
	"The area is given in the 0 to 1000 coordinates of the screenshot. Keep using those for clicks, not positions in the zoomed image.",

	"Pixels from the left edge of the screenshot",
	"From 0 at the left edge of the screenshot to 1000 at the right edge",

	"Pixels from the top edge of the screenshot",
	"From 0 at the top edge of the screenshot to 1000 at the bottom edge",
)

func makeRelative(tools []tool) []tool {
	list := make([]tool, len(tools))
	for i, t := range tools {
		t.Description = toRelative.Replace(t.Description)
		t.InputSchema = json.RawMessage(toRelative.Replace(string(t.InputSchema)))
		list[i] = t
	}
	return list
}

func (s *Server) toolsFor(ctx context.Context) []tool {
	if isRelative(ctx) {
		return s.relativeTools
	}
	return s.tools
}

func instructionsFor(ctx context.Context) string {
	if isRelative(ctx) {
		return toRelative.Replace(instructions)
	}
	return instructions
}
