//go:build contract

package sessionx

import "github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"

// RejectChatPlanForContract drives the real chat decision without a chat connection.
func RejectChatPlanForContract(name, id string) (string, error) {
	return answerInteraction(bridge.ParsedInteraction{
		Kind: "pl", Session: name, Token: planButtonToken(id), Choice: "reject",
	})
}
