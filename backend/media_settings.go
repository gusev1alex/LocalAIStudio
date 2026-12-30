package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
)

type MediaSettings struct {
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	OutputWidth  int    `json:"output_width"`
	OutputHeight int    `json:"output_height"`
	Steps        int    `json:"steps"`
	Upscaler     string `json:"upscaler"`
}

func defaultMedia(m Model) MediaSettings {
	if m.Kind == "video" {
		steps := 12
		if m.ID == "motion" {
			steps = 4
		}
		return MediaSettings{384, 256, 768, 512, steps, "auto"}
	}
	return MediaSettings{512, 512, 1024, 1024, 18, "auto"}
}
func (m MediaSettings) validate(model Model) error {
	if model.Kind != "photo" && model.Kind != "video" {
		return fmt.Errorf("Выберите фото или видео")
	}
	div := 8
	if model.Kind == "video" {
		div = 32
	}
	for _, v := range []int{m.Width, m.Height} {
		if v < 128 || v > 2048 || v%div != 0 {
			return fmt.Errorf("Исходное разрешение: 128–2048, кратно %d", div)
		}
	}
	for _, v := range []int{m.OutputWidth, m.OutputHeight} {
		if v < 128 || v > 8192 || v%8 != 0 || model.Kind == "video" && v%16 != 0 {
			return fmt.Errorf("Выход: 128–8192, кратно 8 (видео 16)")
		}
	}
	if m.OutputWidth < m.Width || m.OutputHeight < m.Height || m.OutputWidth*m.Height != m.OutputHeight*m.Width {
		return fmt.Errorf("Выход должен быть не меньше исходника и сохранять пропорции")
	}
	if model.ID == "motion" && m.Steps != 4 {
		return fmt.Errorf("AnimateDiff Lightning поддерживает ровно 4 шага")
	}
	if m.Steps < 1 || m.Steps > 80 {
		return fmt.Errorf("Число шагов: 1–80")
	}
	if m.Upscaler != "auto" && m.Upscaler != "bicubic" && m.Upscaler != "metalfx" {
		return fmt.Errorf("Неизвестный апскейлер")
	}
	return nil
}
func (s MediaSettings) estimate(model Model, accelerated bool) int {
	_, _, base := estimates(model, 0)
	d := defaultMedia(model)
	frames := 1
	if model.Kind == "video" {
		frames = 8
		if model.ID == "ltx" {
			frames = 25
		}
	}
	// Conservative pipeline baseline plus size-dependent intermediate tensors,
	// original generated frames and one scaled frame. Steps affect time, not peak.
	pixels := s.Width * s.Height
	baseline := d.Width * d.Height
	// A model's baseline includes fixed weights plus resolution-dependent activations.
	fixed := base * 55 / 100
	variable := base - fixed
	// Frame count is fixed by the selected video pipeline. The default already
	// includes its baseline frame count; scaling the source pixel area scales the
	// activation allowance conservatively. Additional output is streamed one frame
	// at a time, so do not allocate every upscaled video frame in the estimate.
	activation := max(variable/4, variable*pixels/baseline)
	output := (s.OutputWidth*s.OutputHeight*16 + pixels*frames*4) / (1 << 20)
	if !accelerated {
		fixed = fixed * 3 / 2
		activation = activation * 3 / 2
	}
	return fixed + activation + output
}
func mediaFromForm(r *http.Request, m Model) MediaSettings {
	q := defaultMedia(m)
	for k, p := range map[string]*int{"width": &q.Width, "height": &q.Height, "output_width": &q.OutputWidth, "output_height": &q.OutputHeight, "steps": &q.Steps} {
		if v := strings.TrimSpace(r.FormValue(k)); v != "" {
			*p, _ = strconv.Atoi(v)
		}
	}
	if v := r.FormValue("upscaler"); v != "" {
		q.Upscaler = v
	}
	return q
}
func (s *Studio) mediaEstimateHandler(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Model string `json:"model"`
		MediaSettings
	}
	if r.Method != "POST" || decode(r, 4096, &q) != nil {
		fail(w, 400, "Некорректные настройки")
		return
	}
	m, e := s.find(q.Model)
	if e != nil {
		fail(w, 404, e.Error())
		return
	}
	if e = q.MediaSettings.validate(m); e != nil {
		fail(w, 400, e.Error())
		return
	}
	n := q.MediaSettings.estimate(m, s.deps["mps"] || s.deps["torch_cuda"])
	writeJSON(w, 200, map[string]any{"estimate_mib": n, "budget_mib": s.getPolicy().capacity(), "fits": n <= s.getPolicy().capacity(), "step_count": q.Steps})
}

func mediaUpscalerUsed(path string) string {
	f, e := os.Open(path)
	if e != nil {
		return ""
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return ""
	}
	if _, e = f.Seek(max(0, st.Size()-16384), io.SeekStart); e != nil {
		return ""
	}
	b, e := io.ReadAll(io.LimitReader(f, 16384))
	if e != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if value, ok := strings.CutPrefix(line, "Upscaling:"); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
