// Upstream prompt composition for media requests.
//
// Muse.ai exposes no model-side parameter for size, aspect ratio or video
// length: the chat composer only takes text. A request that sets those fields
// must therefore reach upstream *in the instruction*, otherwise the field is
// silently ignored and the caller gets a different picture than it asked for.
// Composition lives here so every media transport composes identically and the
// history record keeps the caller's own wording.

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
// composer. The caller's prompt is preserved; direction is appended.
func (r ImageRequest) PromptForUpstream() string {
	base := strings.TrimSpace(r.Prompt)
	if base == "" {
		base = "Create an image."
	}
	parts := make([]string, 0, 4)
	if r.IsEdit() {
		count := len(r.References)
		parts = append(parts, fmt.Sprintf(
			"Edit the %d reference image(s) attached to this message, using only these attachments and no earlier media: %s",
			count, base))
	} else {
		parts = append(parts, "Create a brand-new image from scratch (no earlier media, no asking for an original): "+base)
	}
	if instruction := aspectInstruction(r.Size, r.AspectRatio); instruction != "" {
		parts = append(parts, instruction)
	}
	if r.IsEdit() {
		parts = append(parts, "Return a clean picture: remove all text, watermarks, signatures and logos that came from the references")
	}
	return strings.Join(parts, ". ")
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
