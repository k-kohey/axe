package preview

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCaptureStill(t *testing.T) {
	t.Parallel()
	// frames returns one picture per call; the last one repeats.
	frames := func(pictures ...string) func(context.Context) ([]byte, error) {
		return func(context.Context) ([]byte, error) {
			picture := pictures[0]
			if len(pictures) > 1 {
				pictures = pictures[1:]
			}
			return []byte(picture), nil
		}
	}

	t.Run("waits for the launch animation", func(t *testing.T) {
		got, err := captureStill(context.Background(), frames("fade 1", "fade 2", "preview"), time.Millisecond, time.Minute)
		if err != nil || string(got) != "preview" {
			t.Errorf("got %q, %v", got, err)
		}
	})

	t.Run("captures a preview that never stops moving", func(t *testing.T) {
		var n byte
		moving := func(context.Context) ([]byte, error) { n++; return []byte{n}, nil }
		got, err := captureStill(context.Background(), moving, time.Millisecond, 10*time.Millisecond)
		if err != nil || len(got) != 1 || got[0] != n {
			t.Errorf("got %v, %v, want the last picture %d", got, err, n)
		}
	})

	t.Run("reports a failed capture", func(t *testing.T) {
		want := errors.New("no screen")
		failing := func(context.Context) ([]byte, error) { return nil, want }
		if _, err := captureStill(context.Background(), failing, time.Millisecond, time.Minute); !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	})

	t.Run("stops when canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := captureStill(ctx, frames("a", "b"), time.Minute, time.Minute); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want canceled", err)
		}
	})
}
