package tool

import (
	"fmt"
	"strings"

	"github.com/ponygates/icode/internal/types"
)

// ResultText renders a tool result into the single string that gets stored as
// a RoleTool message. Both the main engine and the sub-agent runner must use
// this, otherwise a failure that carried partial output loses its error and
// the model sees a tool_result that looks successful-but-empty and has nothing
// to correct.
//
// Rules:
//   - success: the content, verbatim (possibly empty for silent tools).
//   - failure: the content (if any) followed by the error, so the model sees
//     what ran AND why it failed.
//   - nil result: a stable placeholder, never an empty string — an empty
//     tool_result is what breaks strict tool_use pairing.
func ResultText(res *types.ToolResult) string {
	if res == nil {
		return "Error: tool produced no result"
	}
	content := strings.TrimSpace(res.Content)
	errText := strings.TrimSpace(res.Error)
	switch {
	case res.Success:
		if content == "" {
			return "(no output)"
		}
		return content
	case errText == "":
		if content == "" {
			return "Error: tool failed without a message"
		}
		return content
	case content == "":
		return "Error: " + errText
	default:
		return fmt.Sprintf("%s\n\nError: %s", content, errText)
	}
}
