package daemon

import (
	"context"
	"testing"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/localmodels"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/provider/native"
)

func TestModelInvokeAssignsManagedKitInferencePriority(t *testing.T) {
	tests := []struct {
		name        string
		runtimeType string
		payload     map[string]any
		want        string
	}{
		{
			name:        "stateless non-streaming local kit gets background",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-lib-qwen/qwen3.5-35b"},
			want:        native.SkydivePriorityBackground,
		},
		{
			name:        "stateless non-streaming remote kit gets background",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-lib-remote.0123456789abcdef01234567/qwen4"},
			want:        native.SkydivePriorityBackground,
		},
		{
			name:        "background memory-agent non-streaming session_key gets background",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-lib-qwen/qwen3.5-35b", "session_key": "memory-task/1"},
			want:        native.SkydivePriorityBackground,
		},
		{
			name:        "streaming local kit gets foreground",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-lib-qwen/qwen3.5-35b", "stream_deltas": true},
			want:        native.SkydivePriorityForeground,
		},
		{
			name:        "streaming voice session warmup gets foreground for turn reuse",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-lib-qwen/qwen3.5-35b", "session_key": "voice:1", "stream_deltas": true, "warmup": true},
			want:        native.SkydivePriorityForeground,
		},
		{
			name:        "pinned resident session turn gets foreground",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-lib-qwen/qwen3.5-35b", "session_key": "voice:1", "expected_session_instance_id": "inst-1"},
			want:        native.SkydivePriorityForeground,
		},
		{
			name:        "byok endpoint gets no skydive priority",
			runtimeType: "pi",
			payload:     map[string]any{"model": "localmodels-byok/demo"},
			want:        "",
		},
		{
			name:        "non-pi runtime gets no skydive priority",
			runtimeType: "codex",
			payload:     map[string]any{"model": "localmodels-lib-qwen/qwen3.5-35b"},
			want:        "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			invoker := newFakeModelInvoker()
			d, stream := modelInvokeFixture(t, invoker)
			command := modelInvokeCommand("invoke-prio", tc.payload)
			command.RuntimeType = tc.runtimeType
			if err := d.handleModelInvoke(context.Background(), stream, command); err != nil {
				t.Fatal(err)
			}
			req := <-invoker.started
			close(invoker.release)
			_ = waitForModelInvoked(t, stream, "invoke-prio")
			if req.InferencePriority != tc.want {
				t.Fatalf("InferencePriority = %q, want %q (model=%q)", req.InferencePriority, tc.want, req.Model)
			}
		})
	}
}

func TestApplyPiBindingSetsForegroundPriorityForManagedKits(t *testing.T) {
	tests := []struct {
		name string
		spec provider.OperationSpec
		want string
	}{
		{
			name: "local_kit_run_gets_foreground",
			spec: provider.OperationSpec{
				Provider: "pi",
				Model:    "localmodels-lib-qwen/qwen3.5-35b",
			},
			want: native.SkydivePriorityForeground,
		},
		{
			name: "remote_kit_via_default_model_gets_foreground",
			spec: provider.OperationSpec{
				Provider:     "pi",
				Model:        "default",
				DefaultModel: "localmodels-lib-remote.0123456789abcdef01234567/qwen4",
			},
			want: native.SkydivePriorityForeground,
		},
		{
			name: "explicit_background_override_is_preserved",
			spec: provider.OperationSpec{
				Provider:          "pi",
				Model:             "localmodels-lib-qwen/qwen3.5-35b",
				InferencePriority: native.SkydivePriorityBackground,
			},
			want: native.SkydivePriorityBackground,
		},
		{
			name: "byok_leaves_priority_empty",
			spec: provider.OperationSpec{
				Provider: "pi",
				Model:    "localmodels-byok/demo",
			},
			want: "",
		},
		{
			name: "non_pi_leaves_priority_empty",
			spec: provider.OperationSpec{
				Provider: "codex",
				Model:    "localmodels-lib-qwen/qwen3.5-35b",
			},
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			spec := tc.spec
			applyPiBinding(&spec, localmodels.PiModelBinding{})
			if spec.InferencePriority != tc.want {
				t.Fatalf("InferencePriority = %q, want %q", spec.InferencePriority, tc.want)
			}
		})
	}
}
