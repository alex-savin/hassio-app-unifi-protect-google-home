// Package brand holds the add-on's icon for the pages the bridge serves:
// the ingress Web UI and the Google account-linking page.
package brand

import _ "embed"

// IconSVG is the add-on icon: the same artwork as the add-on store's
// icon.svg, from which icon.png is rendered. A test keeps the two equal.
//
//go:embed icon.svg
var IconSVG string
