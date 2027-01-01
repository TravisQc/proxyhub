package detection

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
)

type probeDeferralContextKey struct{}

type probeDeferral struct {
	mu     sync.Mutex
	err    error
	cancel context.CancelFunc
}

func (s *probeDeferral) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func markProbeDeferred(ctx context.Context, err error) {
	state, _ := ctx.Value(probeDeferralContextKey{}).(*probeDeferral)
	if state == nil || err == nil {
		return
	}
	state.mu.Lock()
	if state.err == nil {
		state.err = err
	}
	state.mu.Unlock()
	if state.cancel != nil {
		state.cancel()
	}
}

func ProbeDeferred(err error) bool {
	return errors.Is(err, ErrProbeQueueFull) || errors.Is(err, ErrCoordinatorClosed) || errors.Is(err, context.Canceled)
}

func probeDeferredText(text string) bool {
	return strings.Contains(text, ErrProbeQueueFull.Error()) || strings.Contains(text, ErrCoordinatorClosed.Error()) || strings.Contains(text, context.Canceled.Error())
}

func probeValueFailure(value any) error {
	deferred, cancelled := false, false
	switch value := value.(type) {
	case TestResult:
		deferred, cancelled = value.Retryable, value.Cancelled
	case ExamReport:
		deferred, cancelled = value.Retryable, value.Cancelled
	case []Result:
		for _, result := range value {
			deferred = deferred || result.Retryable
			cancelled = cancelled || result.Cancelled
		}
	}
	if cancelled {
		return context.Canceled
	}
	if deferred {
		return errors.New("detection: probe deferred; retry later")
	}
	return nil
}

// publicProbeValue copies shared results for each reader and removes free-form
// transport/adapter errors that can contain node credentials or private URLs.
func publicProbeValue[T any](value T) T {
	var copy T
	data, err := json.Marshal(value)
	if err != nil {
		return copy
	}
	var document any
	if json.Unmarshal(data, &document) != nil {
		return copy
	}
	sanitizeProbeDocument(document)
	data, err = json.Marshal(document)
	if err != nil || json.Unmarshal(data, &copy) != nil {
		var zero T
		return zero
	}
	return copy
}

func sanitizeProbeDocument(value any) {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if text, ok := child.(string); ok && text != "" && (strings.EqualFold(key, "error") || key == "fail_detail") {
				reason := strings.TrimPrefix(text, "probe failed: ")
				switch reason {
				case FailReasonTimeout, FailReasonRefused, FailReasonUnreachable, FailReasonHandshake, FailReasonProtocol, FailReasonOther:
				default:
					reason = ClassifyFailureText(text)
				}
				value[key] = "probe failed: " + reason
			} else {
				sanitizeProbeDocument(child)
			}
		}
	case []any:
		for _, child := range value {
			sanitizeProbeDocument(child)
		}
	}
}
