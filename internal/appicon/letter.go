package appicon

import (
	"fmt"
	"html"
	"unicode"
)

// letterSVG is the dashboard's own letter tile (.letter in Tile.svelte: white on
// --primary) as an image. Square: whoever shows it rounds the corners, as for any
// other icon.
const letterSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` +
	`<rect width="64" height="64" fill="hsl(216,90%%,54%%)"/>` +
	`<text x="32" y="32" dy=".35em" text-anchor="middle" fill="#fff"` +
	` font-family="system-ui,sans-serif" font-size="32" font-weight="600">%s</text></svg>`

// Letter is the stand-in for an app that has no icon file: an SVG of the first
// letter or digit of its id, "?" when it has none.
func Letter(id string) []byte {
	letter := "?"
	for _, r := range id {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			letter = string(unicode.ToUpper(r))
			break
		}
	}
	return []byte(fmt.Sprintf(letterSVG, html.EscapeString(letter)))
}
