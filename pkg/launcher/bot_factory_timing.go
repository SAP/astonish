package launcher

import (
	"context"

	"github.com/SAP/astonish/pkg/store/entstore"
)

// Factory spans are diagnostic aggregates, not required input reads. In particular,
// never subtract them from admission-to-model latency: only the nested content and
// Home read intervals identify required I/O. Values are outside entstore's stages.
const (
	BotStageFactoryScope entstore.BotExecutionStage = 40 + iota
	BotStageFactorySession
	BotStageFactoryModel
	BotStageFactoryPrepare
	BotStageFactoryIsolation
	BotStageFactorySharedRuntime
	BotStageFactoryCredentials
	BotStageFactoryInputs
	BotStageFactoryMemory
	BotStageFactoryGuidance
	BotStageFactoryChat
	BotStageFactoryDocuments
	BotStageFactoryRecall
)

// BotFactoryStageName describes launcher-owned diagnostic stages without widening
// the persistence layer's stage vocabulary or exposing any request payload.
func BotFactoryStageName(stage entstore.BotExecutionStage) string {
	switch stage {
	case BotStageFactoryScope:
		return "factory_scope"
	case BotStageFactorySession:
		return "factory_session"
	case BotStageFactoryModel:
		return "factory_model"
	case BotStageFactoryPrepare:
		return "factory_prepare"
	case BotStageFactoryIsolation:
		return "factory_isolation"
	case BotStageFactorySharedRuntime:
		return "factory_shared_runtime"
	case BotStageFactoryCredentials:
		return "factory_credentials"
	case BotStageFactoryInputs:
		return "factory_inputs"
	case BotStageFactoryMemory:
		return "factory_memory"
	case BotStageFactoryGuidance:
		return "factory_guidance"
	case BotStageFactoryChat:
		return "factory_chat"
	case BotStageFactoryDocuments:
		return "factory_documents"
	case BotStageFactoryRecall:
		return "factory_recall"
	default:
		return stage.String()
	}
}

func observeBotFactoryStage(ctx context.Context, stage entstore.BotExecutionStage) func(error) {
	return entstore.ObserveBotExecutionStage(ctx, stage)
}
