package transcript

// Media is an image attachment referenced by a step's media JSON. The byte
// loading and content-type verification stay in the node runtime.
type AgyMedia struct {
	Mime string `json:"mime_type"`
	URI  string `json:"uri"`
	Data string `json:"data"`
}

// IsImage reports whether the media is a supported raster image with a source.
func (m AgyMedia) IsImage() bool {
	switch m.Mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return m.URI != "" || m.Data != ""
	}
	return false
}
