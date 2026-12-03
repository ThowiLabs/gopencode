package tui

// The /credits dialog (gopencode-only: opencode has no /credits
// command). It is a text dialog in the style of the help dialog:
// title, body lines, "ok enter" footer. Esc/Enter close it through
// the generic list-dialog keys (no selectable rows, so Enter falls
// through runDialogAction to closeDialog).

// dialogCredits is the /credits dialog kind. It lives outside the
// iota block in dialog.go so this gopencode-only addition does not
// renumber the ocd-cloned kinds.
const dialogCredits dialogKind = 100

// creditsBody is the dialog text: what gopencode is, credit to the
// original opencode project, and credit to gopencode's author.
// Lines fit the dialog width (indent 3, 2-cell right margin),
// like the help body.
func creditsBody() []string {
	return []string{
		"gopencode is a pure Go rewrite of opencode,",
		"shipped as a single static binary.",
		"",
		"Original project: opencode",
		"github.com/anomalyco/opencode",
		"",
		"gopencode author: ThowiLabs",
		"github.com/ThowiLabs",
	}
}

// creditsDialog builds the /credits dialog (same shape as the help
// dialog: title + body + "ok enter" footer).
func creditsDialog() *listDialog {
	d := &listDialog{
		title: "Credits", titleWhite: true, headerRight: "esc/enter", indent: 3,
		footer: &dialogFooter{
			right: []footerPart{{text: "ok"}, {text: " enter", muted: true}},
		},
		footerTrail: true,
	}
	d.list = nil
	d.helpBody = creditsBody()
	return d
}
