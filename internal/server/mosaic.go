package server

import "fmt"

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
	// Cuts are the frames that each range.cut removes, counted before that cut. All other frames of a window count the
	// program before the first cut.
	Cuts [][2]int `json:"cuts,omitempty"`
	// LateMosaic is the ID of a mosaic that stands after a cut, which makes the window unsupported.
	LateMosaic string `json:"-"`
}

// AfterCuts gives the frame of the finished program for a frame that counts the program before the cuts. A frame that a
// cut removes becomes the next one that is left.
func AfterCuts(frame int, cuts [][2]int) int {
	for _, cut := range cuts {
		if frame > cut[0] {
			frame = max(cut[0], frame-(cut[1]-cut[0]))
		}
	}
	return frame
}

// FrameSpan names a range of program frames for the user.
func FrameSpan(from, to, fps int) string {
	return fmt.Sprintf("program frames %d–%d (%.2f–%.2f s)", from, to, float64(from)/float64(fps), float64(to)/float64(fps))
}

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
