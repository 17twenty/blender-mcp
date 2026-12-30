// Package addon embeds the Python half of the bridge, so the add-on that
// `install` writes into Blender and the script a headless Blender runs are
// the same bytes as the Go binary that talks to them. Two copies that could
// drift is how the old repository ended up with an installed add-on nobody
// could match to a commit.
package addon

import _ "embed"

// ModuleName is the add-on's module name inside Blender (addon_utils.enable).
const ModuleName = "blender_mcp"

// FileName is the file `install` writes into Blender's addons directory.
const FileName = ModuleName + ".py"

// Source is the add-on.
//
//go:embed blender_mcp.py
var Source []byte
