// Package web holds the browser page, built into the binary.
package web

import "embed"

// Files holds the media page (index.html, app.js), the chat page (chat.html, chat.js) and style.css.
//
//go:embed index.html app.js style.css chat.html chat.js
var Files embed.FS
