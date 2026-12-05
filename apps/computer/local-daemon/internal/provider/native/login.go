package native

import (
	"errors"
	"runtime"
)

// RuntimeLoginInvocation builds the foreground command used by `runtime login`.
// It preserves each Runtime's packaged entry point instead of starting a GUI
// carrier without the Node-mode arguments the Daemon uses.
func RuntimeLoginInvocation(kind, program string, env map[string]string) (Invocation, error) {
	switch kind {
	case "dsh":
		return DSHInvocation(program, env), nil
	case "zcode":
		inv := ZCodeInvocation(program, env)
		if runtime.GOOS == "windows" && len(inv.Leading) >= 1 {
			inv.Leading = append([]string(nil), inv.Leading[:1]...)
			inv.Leading = append(inv.Leading, "login")
		} else {
			inv.Leading = []string{"login"}
		}
		return inv, nil
	case "stepcode":
		inv := StepcodeInvocation(program, env)
		inv.Leading = append([]string(nil), inv.Leading...)
		inv.Leading = append(inv.Leading, "login")
		return inv, nil
	case "codex", "claude", "pi", "antigravity":
		return NewInvocation(program, nil).WithEnvironment(env), nil
	default:
		return Invocation{}, errors.New("unsupported Runtime login")
	}
}
