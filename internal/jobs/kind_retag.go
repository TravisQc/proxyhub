package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// retagAllKind implements batch recomputation of node tags.
// It iterates through the node pool and calls recompute for each node,
// persisting progress after each node for resumability.
type retagAllKind struct {
	nodePool  func() ([]RetagNode, error)
	recompute func(userID int64, nodeKey string) error
}

// RetagNode identifies a node within its owner's pool.
type RetagNode struct {
	UserID  int64
	NodeKey string
}

// NewRetagAllKind creates a retag_all kind that recomputes tags for all nodes.
func NewRetagAllKind(store interface {
	ListRetagNodes() ([]RetagNode, error)
	RecomputeNodeTagsForUser(userID int64, nodeKey string) error
}) Kind {
	if store == nil {
		return &retagAllKind{
			nodePool:  func() ([]RetagNode, error) { return nil, nil },
			recompute: func(int64, string) error { return nil },
		}
	}
	return &retagAllKind{
		nodePool:  store.ListRetagNodes,
		recompute: store.RecomputeNodeTagsForUser,
	}
}

func (k *retagAllKind) Name() string {
	return "retag_all"
}

func (k *retagAllKind) Resumable() bool {
	return true
}

// Run executes the batch retagging operation.
// cursor is the number of nodes already processed (empty string = start from beginning).
// Emits progress events for UI display and calls progress() after each node for persistence.
func (k *retagAllKind) Run(
	ctx context.Context,
	params json.RawMessage,
	cursor string,
	emit func(json.RawMessage),
	progress func(cursor string),
) error {
	pool, err := k.nodePool()
	if err != nil {
		return err
	}
	total := len(pool)

	// Parse cursor to determine starting position
	start := 0
	if cursor != "" {
		parsed, err := strconv.Atoi(cursor)
		if err != nil {
			return fmt.Errorf("invalid cursor %q: %w", cursor, err)
		}
		start = parsed
	}

	// Emit start event
	startEvent := map[string]interface{}{
		"phase":     "start",
		"total":     total,
		"processed": start,
	}
	if data, err := json.Marshal(startEvent); err == nil {
		emit(data)
	}

	// Process nodes from cursor position
	for i := start; i < total; i++ {
		// Check for cancellation
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		node := pool[i]
		if err := k.recompute(node.UserID, node.NodeKey); err != nil {
			// Continue on error, emit error event
			errEvent := map[string]interface{}{
				"phase":    "error",
				"nodeKey":  node.NodeKey,
				"error":    err.Error(),
				"progress": i + 1,
				"total":    total,
			}
			if data, err := json.Marshal(errEvent); err == nil {
				emit(data)
			}
		}

		// Update cursor after each node
		newCursor := strconv.Itoa(i + 1)
		progress(newCursor)

		// Emit progress event
		progressEvent := map[string]interface{}{
			"phase":     "progress",
			"nodeKey":   node.NodeKey,
			"processed": i + 1,
			"total":     total,
		}
		if data, err := json.Marshal(progressEvent); err == nil {
			emit(data)
		}
	}

	// Emit completion event
	doneEvent := map[string]interface{}{
		"phase":     "done",
		"processed": total,
		"total":     total,
	}
	if data, err := json.Marshal(doneEvent); err == nil {
		emit(data)
	}

	return nil
}
