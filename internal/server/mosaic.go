package server

// MosaicWindow identifies a clip occurrence in program-frame coordinates that a detector matte can cover.
type MosaicWindow struct {
	Clip      string `json:"clip"`
	Source    string `json:"source"`
	FromFrame int    `json:"from_frame"`
	ToFrame   int    `json:"to_frame"`
	FPS       int    `json:"fps"`
	Reason    string `json:"reason,omitempty"`
}
