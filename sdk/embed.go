// Package sdk holds the extension SDK: the template `beacon ext new` copies, the Script Command helper
// libraries (node/, python/, shell/) and the TypeScript types for extension authors (beacon-sdk.ts).
package sdk

import "embed"

//go:embed template
var Template embed.FS
