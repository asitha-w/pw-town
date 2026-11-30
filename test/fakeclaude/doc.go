// Package fakeclaude holds test/fakeclaude/claude, a stand-in for `claude -p --output-format
// stream-json` that replays recorded runs from fixtures/ (tests never call real Claude), and a
// test that replays them. See the comment at the top of the script for how a fixture is chosen.
package fakeclaude
