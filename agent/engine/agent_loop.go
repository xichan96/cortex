package engine

import (
	"strings"

	"github.com/xichan96/cortex/agent/types"
)

const maxRecentKeys = 20

type doomLoopState struct {
	recentKeys   []string
	recentInputs []map[string]interface{}
}

func (s *doomLoopState) appendSteps(steps []types.ToolCallData) {
	for _, step := range steps {
		toolInput, _ := step.Action.ToolInput.(map[string]interface{})
		s.recentKeys = append(s.recentKeys, generateLoopKey(step.Action.Tool, toolInput))
		s.recentInputs = append(s.recentInputs, toolInput)
	}
	if len(s.recentKeys) > maxRecentKeys {
		s.recentKeys = s.recentKeys[len(s.recentKeys)-maxRecentKeys:]
		s.recentInputs = s.recentInputs[len(s.recentInputs)-maxRecentKeys:]
	}
}

func (s *doomLoopState) shouldStop(threshold int, onDoomLoop func(string, map[string]interface{}) bool) bool {
	doom, lastKey := checkDoomLoop(s.recentKeys, threshold)
	if !doom {
		return false
	}
	toolName := lastKey
	if idx := strings.Index(lastKey, ":"); idx > 0 {
		toolName = lastKey[:idx]
	}
	var lastInput map[string]interface{}
	for i := len(s.recentKeys) - 1; i >= 0; i-- {
		if s.recentKeys[i] == lastKey {
			lastInput = s.recentInputs[i]
			break
		}
	}
	return onDoomLoop == nil || !onDoomLoop(toolName, lastInput)
}

func generateLoopKey(toolName string, args map[string]interface{}) string {
	if toolName == "execute_command" || toolName == "Bash" {
		if cmd, ok := args["command"].(string); ok {
			cmd = strings.TrimSpace(cmd)
			parts := strings.Fields(cmd)
			if len(parts) >= 2 {
				return toolName + ":" + parts[0] + " " + parts[1]
			}
			return toolName + ":" + cmd
		}
	}
	return generateToolCacheKey(toolName, args)
}

func checkDoomLoop(recentKeys []string, threshold int) (doom bool, lastKey string) {
	if threshold <= 0 || len(recentKeys) < threshold {
		return false, ""
	}
	counts := make(map[string]int)
	for _, key := range recentKeys {
		counts[key]++
	}
	for _, key := range recentKeys {
		if counts[key] >= threshold {
			return true, key
		}
	}
	return false, ""
}

// buildNextMessages appends one assistant turn (with tool_calls) and following tool
// messages to the full previous transcript so the model retains prior tool outputs on
// the next iteration.
func (ae *AgentEngine) buildNextMessages(previousMessages []types.Message, result *types.AgentResult) []types.Message {
	if result == nil {
		return previousMessages
	}
	if result.Output == "" && len(result.IntermediateSteps) == 0 {
		return previousMessages
	}
	n := len(previousMessages)
	added := types.MessagesFromToolSteps(result.Output, result.IntermediateSteps)
	if len(added) == 0 {
		out := make([]types.Message, n, n+1)
		copy(out, previousMessages)
		return append(out, types.Message{Role: "assistant", Content: result.Output})
	}
	out := make([]types.Message, n, n+len(added))
	copy(out, previousMessages)
	return append(out, added...)
}
