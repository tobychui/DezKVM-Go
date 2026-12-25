package mcp

/*
	Turns a captured JPEG frame into something a vision model can work with.

	Models shrink large images before looking at them and then report positions
	in the shrunken picture, so clicks based on a raw 1080p frame would land in
	the wrong place. Sending an image that is small enough to be left alone keeps
	both sides talking about the same pixels.
*/

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"math"
)

const (
	maxViewWidth  = 1280
	maxViewHeight = 960
	maxZoom       = 3 // enlarging further only makes the blur bigger

	screenshotQuality = 80
	zoomQuality       = 90
)

// area is a part of the screen, as fractions of its width and height.
type area struct {
	left, top, right, bottom float64
}

var wholeScreen = area{0, 0, 1, 1}

// fitView returns the size a picture is shown to the agent at.
func fitView(width, height, maxScale float64) (int, int) {
	scale := min(maxViewWidth/width, maxViewHeight/height, maxScale)
	return max(1, int(math.Round(width*scale))), max(1, int(math.Round(height*scale)))
}

// renderView cuts an area out of a JPEG frame and scales it for the agent.
func renderView(frame []byte, part area) (view []byte, width, height int, err error) {
	maxScale, quality := 1.0, screenshotQuality
	if part != wholeScreen {
		maxScale, quality = maxZoom, zoomQuality
	} else {
		// A small enough frame can be passed on without touching it
		info, err := jpeg.DecodeConfig(bytes.NewReader(frame))
		if err != nil {
			return nil, 0, 0, err
		}
		width, height = fitView(float64(info.Width), float64(info.Height), maxScale)
		if width == info.Width && height == info.Height {
			return frame, width, height, nil
		}
	}

	decoded, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return nil, 0, 0, err
	}
	source, ok := decoded.(*image.YCbCr)
	if !ok {
		return nil, 0, 0, fmt.Errorf("unexpected pixel format %T", decoded)
	}

	// Scaling the three planes separately avoids a round trip through RGB
	size := source.Bounds().Size()
	width, height = fitView(
		(part.right-part.left)*float64(size.X),
		(part.bottom-part.top)*float64(size.Y), maxScale)
	scaled := image.NewYCbCr(image.Rect(0, 0, width, height), image.YCbCrSubsampleRatio444)

	chromaX, chromaY := chromaDivisors(source.SubsampleRatio)
	chroma := image.Pt((size.X+chromaX-1)/chromaX, (size.Y+chromaY-1)/chromaY)
	scalePlane(scaled.Y, width, height, source.Y, source.YStride, size, part)
	scalePlane(scaled.Cb, width, height, source.Cb, source.CStride, chroma, part)
	scalePlane(scaled.Cr, width, height, source.Cr, source.CStride, chroma, part)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, scaled, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return out.Bytes(), width, height, nil
}

func chromaDivisors(ratio image.YCbCrSubsampleRatio) (x, y int) {
	switch ratio {
	case image.YCbCrSubsampleRatio422:
		return 2, 1
	case image.YCbCrSubsampleRatio420:
		return 2, 2
	case image.YCbCrSubsampleRatio440:
		return 1, 2
	case image.YCbCrSubsampleRatio411:
		return 4, 1
	case image.YCbCrSubsampleRatio410:
		return 4, 2
	}
	return 1, 1
}

// samples lists which source pixels one output pixel covers and how much each
// of them counts.
type samples struct {
	first   int
	weights []float32
}

func coverage(from, to float64, sourceLength, outputLength int) []samples {
	step := (to - from) / float64(outputLength)
	covered := make([]samples, outputLength)
	for i := range covered {
		start := from + float64(i)*step
		end := start + step
		first := min(int(start), sourceLength-1)
		last := max(first, min(int(math.Ceil(end))-1, sourceLength-1))

		weights := make([]float32, last-first+1)
		var total float32
		for j := range weights {
			pixel := float64(first + j)
			weights[j] = float32(max(0, min(end, pixel+1)-max(start, pixel)))
			total += weights[j]
		}
		if total <= 0 {
			weights[0], total = 1, 1
		}
		for j := range weights {
			weights[j] /= total
		}
		covered[i] = samples{first, weights}
	}
	return covered
}

// scalePlane averages all the pixels an output pixel covers. Skipping pixels
// instead would drop the thin strokes that make up text.
func scalePlane(dst []byte, dstWidth, dstHeight int, src []byte, stride int, size image.Point, part area) {
	columns := coverage(part.left*float64(size.X), part.right*float64(size.X), size.X, dstWidth)
	rows := coverage(part.top*float64(size.Y), part.bottom*float64(size.Y), size.Y, dstHeight)

	sum := make([]float32, size.X)
	for y, row := range rows {
		clear(sum)
		for j, weight := range row.weights {
			line := src[(row.first+j)*stride:][:size.X]
			for x, value := range line {
				sum[x] += weight * float32(value)
			}
		}
		out := dst[y*dstWidth:][:dstWidth]
		for x, column := range columns {
			var value float32
			for j, weight := range column.weights {
				value += weight * sum[column.first+j]
			}
			out[x] = uint8(min(255, value+0.5))
		}
	}
}
