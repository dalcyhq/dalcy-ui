// Package web holds the browser page, built into the binary.
package web

import "embed"

// Files holds the media page: index.html, app.js, the timeline (timeline.js), the viewer (viewer.js), the agent
// drawer (drawer.js), the plan cards (plans.js) and style.css.
//
//go:embed index.html app.js timeline.js viewer.js drawer.js plans.js style.css
var Files embed.FS
