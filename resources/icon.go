package resources

import _ "embed"

// IconPNG holds the 256x256 transparent application icon PNG embedded at compile time
// for the window/taskbar icon, desktop notifications, and in-app brand marks.
//
//go:embed icon.png
var IconPNG []byte
