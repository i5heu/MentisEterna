package llm

import "context"

// Optional context-aware extensions of the pre-context client interfaces.
// The original interfaces (Embedder, Generator, AutoTagger,
// SubTaskGenerator) predate contexts and are kept unchanged so every
// existing mock and wrapper keeps compiling. Production clients
// (*EmbeddingClient, *ChatClient) implement the context-aware methods, so
// canceling a job run's context aborts the in-flight HTTP request itself
// (the requests are built with http.NewRequestWithContext and the
// throttled transport honors req.Context() for cooldowns, slot waits, and
// retries). Third-party implementations that only satisfy the original
// interface keep working through the fallback helpers below — they just
// cannot be interrupted mid-call.

// ContextEmbedder is implemented by embedders that accept a context for
// in-flight cancellation.
type ContextEmbedder interface {
	GenerateEmbeddingContext(ctx context.Context, text string) ([]float64, error)
}

// ContextGenerator is implemented by title generators that accept a context.
type ContextGenerator interface {
	GenerateTitleContext(ctx context.Context, text string) (string, error)
}

// ContextAutoTagger is implemented by auto taggers that accept a context.
type ContextAutoTagger interface {
	SuggestTagsContext(ctx context.Context, input AutoTagSuggestionInput) (AutoTagSuggestion, error)
}

// ContextSubTaskGenerator is implemented by subtask planners that accept a
// context.
type ContextSubTaskGenerator interface {
	GenerateSubTasksContext(ctx context.Context, input SubTaskGenerationInput) (SubTaskSuggestion, error)
}

// GenerateEmbeddingContext runs an embedding through e, preferring the
// context-aware path when e implements ContextEmbedder and falling back to
// the plain Embedder method otherwise.
func GenerateEmbeddingContext(ctx context.Context, e Embedder, text string) ([]float64, error) {
	if ce, ok := e.(ContextEmbedder); ok {
		return ce.GenerateEmbeddingContext(ctx, text)
	}
	return e.GenerateEmbedding(text)
}

// GenerateTitleContext runs a title generation through g, preferring the
// context-aware path when g implements ContextGenerator.
func GenerateTitleContext(ctx context.Context, g Generator, text string) (string, error) {
	if cg, ok := g.(ContextGenerator); ok {
		return cg.GenerateTitleContext(ctx, text)
	}
	return g.GenerateTitle(text)
}

// SuggestTagsContext runs a tag suggestion through t, preferring the
// context-aware path when t implements ContextAutoTagger.
func SuggestTagsContext(ctx context.Context, t AutoTagger, input AutoTagSuggestionInput) (AutoTagSuggestion, error) {
	if ct, ok := t.(ContextAutoTagger); ok {
		return ct.SuggestTagsContext(ctx, input)
	}
	return t.SuggestTags(input)
}

// GenerateSubTasksContext runs a subtask plan through g, preferring the
// context-aware path when g implements ContextSubTaskGenerator.
func GenerateSubTasksContext(ctx context.Context, g SubTaskGenerator, input SubTaskGenerationInput) (SubTaskSuggestion, error) {
	if cg, ok := g.(ContextSubTaskGenerator); ok {
		return cg.GenerateSubTasksContext(ctx, input)
	}
	return g.GenerateSubTasks(input)
}
