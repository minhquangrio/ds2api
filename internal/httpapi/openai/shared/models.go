package shared

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/config"
)

type ModelsHandler struct {
	Store ConfigReader
}

// providerAvailability is asserted, not part of ConfigReader, so existing
// handler stubs keep compiling.
type providerAvailability interface {
	MuseEnabled() bool
}

type grokAvailability interface {
	GrokEnabled() bool
}

func (h *ModelsHandler) ListModels(w http.ResponseWriter, _ *http.Request) {
	var excluded []string
	if reader, ok := h.Store.(providerAvailability); ok && !reader.MuseEnabled() {
		excluded = append(excluded, "muse")
	}
	if reader, ok := h.Store.(grokAvailability); ok && !reader.GrokEnabled() {
		excluded = append(excluded, "xai")
	}
	if len(excluded) > 0 {
		WriteJSON(w, http.StatusOK, config.OpenAIModelsResponseExcludingOwners(excluded...))
		return
	}
	WriteJSON(w, http.StatusOK, config.OpenAIModelsResponse())
}

func (h *ModelsHandler) GetModel(w http.ResponseWriter, r *http.Request) {
	modelID := strings.TrimSpace(chi.URLParam(r, "model_id"))
	model, ok := config.OpenAIModelByID(h.Store, modelID)
	if !ok {
		WriteOpenAIError(w, http.StatusNotFound, "Model not found.")
		return
	}
	WriteJSON(w, http.StatusOK, model)
}
