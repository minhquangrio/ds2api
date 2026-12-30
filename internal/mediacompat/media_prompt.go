// Upstream prompt composition for media requests.
//
// Image requests pass the caller's prompt verbatim to Muse without synthetic
// wrapper or composition text. Video requests still compose aspect and
// duration instructions into the prompt because muse.ai's composer exposes no
// dedicated duration or aspect-ratio parameters.

package mediacompat

import (
	"fmt"
	"strings"
)

// aspectInstruction maps an OpenAI size or an explicit aspect ratio onto a
// composition sentence. Unknown values are passed through verbatim rather than
// dropped, because muse.ai accepts free-form direction.
func aspectInstruction(size, aspect string) string {
	ratio := strings.ToLower(strings.TrimSpace(aspect))
	shape := strings.ToLower(strings.TrimSpace(size))
	probe := ratio + " " + shape
	switch {
	case containsAny(probe, "9:16", "9/16", "portrait", "720x1280", "1080x1920"):
		return "framed strictly as 9:16 vertical portrait, full-screen and tall, never landscape"
	case containsAny(probe, "16:9", "16/9", "landscape", "1280x720", "1920x1080"):
		return "framed as 16:9 widescreen landscape"
	case containsAny(probe, "1:1", "square", "1024x1024"):
		return "framed as 1:1 square"
	case containsAny(probe, "4:3", "4/3"):
		return "framed as 4:3"
	case containsAny(probe, "3:4", "3/4"):
		return "framed as 3:4 vertical"
	case ratio != "":
		return "framed at aspect ratio " + ratio
	case shape != "":
		return "sized " + shape
	default:
		return ""
	}
}

func containsAny(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(haystack, needle) {
			return true
		}
	}
	return false
}

// PromptForUpstream renders the instruction actually typed into the Muse
// composer for image requests, preserving the caller's prompt verbatim without
// synthetic wrapper, aspect, or cleanup boilerplate.
func (r ImageRequest) PromptForUpstream() string {
	base := strings.TrimSpace(r.Prompt)
	if base == "" {
		return "Create an image."
	}
	return base
}

// PromptForUpstream renders the video instruction with aspect and duration.
func (r VideoRequest) PromptForUpstream() string {
	base := strings.TrimSpace(r.Prompt)
	if base == "" {
		base = "Create a short video."
	}
	seconds := r.DurationSeconds
	if seconds <= 0 {
		seconds = 6
	}
	parts := make([]string, 0, 3)
	switch {
	case len(r.References) > 1:
		parts = append(parts, fmt.Sprintf(
			"Generate a video from the %d reference images attached here (the first is the opening frame, the rest guide subject, scene and style; never use earlier media): %s",
			len(r.References), base))
	case len(r.References) == 1:
		parts = append(parts, "Generate a video whose first frame is exactly the reference image attached here (never use earlier media): "+base)
	default:
		parts = append(parts, "Create a brand-new text-to-video clip (no earlier media): "+base)
	}
	instruction := aspectInstruction(r.Size, r.AspectRatio)
	if instruction == "" {
		instruction = "framed in the most suitable aspect ratio"
	}
	parts = append(parts, fmt.Sprintf("%s, exactly %d seconds long", instruction, seconds))
	return strings.Join(parts, ". ")
}
