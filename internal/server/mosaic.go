package server

// MosaicWindow identifies a clip occurrence in program-frame coordinates that a detector matte can cover.
type MosaicWindow struct {
	Clip      string `json:"clip"`
	Source    string `json:"source"`
	FromFrame int    `json:"from_frame"`
	ToFrame   int    `json:"to_frame"`
	FPS       int    `json:"fps"`
	Reason    string `json:"reason,omitempty"`
	Width     int    `json:"-"` // of the project's picture, 0 when unknown
	// ClipFrom and ClipTo are the program frames in which the clip is visible, its transitions included. Both are 0 when
	// they are unknown.
	ClipFrom int `json:"clip_from_frame"`
	ClipTo   int `json:"clip_to_frame"`
	// Shared are the frames of the window in which a transition also shows another clip. Bare are frames of the clip that
	// no matte can cover.
	Shared []MosaicRange `json:"shared,omitempty"`
	Bare   []MosaicRange `json:"bare,omitempty"`
	// Empty are frames of the window in which the matte is black: the detector drew no box there.
	Empty []MosaicRange `json:"empty,omitempty"`
	// Layers are the layers that the project already has.
	Layers []AppliedLayer `json:"layers,omitempty"`
}

// CutBeforeMosaic is the Reason of a window in a project that has a cut.
const CutBeforeMosaic = "earlier cuts move clip frames, so no mosaic can be placed or changed after a cut; the cut must be undone first"

// AppliedLayer is a layer of the project. SameClip reports a mosaic over the clip and frames of the window that lists
// it. UnclearClip reports one that lies only in frames that this clip and another both show, so it can belong to either.
type AppliedLayer struct {
	ID          string `json:"id"`
	FromFrame   int    `json:"from_frame"`
	ToFrame     int    `json:"to_frame"`
	Mosaic      bool   `json:"mosaic"`
	SameClip    bool   `json:"same_clip"`
	UnclearClip bool   `json:"unclear_clip,omitempty"`
}

// MosaicRange is a part of a clip's frames, with the other clip that is visible there and why no matte can cover it.
type MosaicRange struct {
	Clip      string `json:"clip"`
	FromFrame int    `json:"from_frame"`
	ToFrame   int    `json:"to_frame"`
	Reason    string `json:"reason,omitempty"`
}
