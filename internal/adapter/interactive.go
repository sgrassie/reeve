package adapter

// InteractiveCommand runs a coding CLI in its own interactive mode, attached
// to the user's terminal.
type InteractiveCommand struct {
	Binary string
	Args   []string
	// Env is added to the user's environment.
	Env map[string]string
}

// InteractiveResumer is implemented by adapters whose CLI can reopen a
// headless conversation interactively (reeve attach).
type InteractiveResumer interface {
	InteractiveResume(externalID, model string) InteractiveCommand
}

func interactiveResume(binary string, env map[string]string, resume []string, modelFlag, model string) InteractiveCommand {
	args := append([]string(nil), resume...)
	if model != "" {
		args = append(args, modelFlag, model)
	}
	return InteractiveCommand{Binary: binary, Args: args, Env: mergeEnv(env, nil)}
}

func (a *ClaudeAdapter) InteractiveResume(externalID, model string) InteractiveCommand {
	return interactiveResume(a.cfg.Binary, a.cfg.Env, []string{"--resume", externalID}, "--model", model)
}

func (a *CodexAdapter) InteractiveResume(externalID, model string) InteractiveCommand {
	return interactiveResume(a.cfg.Binary, a.cfg.Env, []string{"resume", externalID}, "-m", model)
}

func (a *OpenCodeAdapter) InteractiveResume(externalID, model string) InteractiveCommand {
	return interactiveResume(a.cfg.Binary, a.cfg.Env, []string{"--session", externalID}, "--model", model)
}

func (a *AntigravityAdapter) InteractiveResume(externalID, model string) InteractiveCommand {
	return interactiveResume(a.cfg.Binary, a.cfg.Env, []string{"--conversation", externalID}, "--model", model)
}

// InteractiveResume on the mock runs `true`, so tests can exercise attach
// without a real CLI.
func (m *MockAdapter) InteractiveResume(externalID, model string) InteractiveCommand {
	args := []string{"--resume", externalID}
	if model != "" {
		args = append(args, "--model", model)
	}
	return InteractiveCommand{Binary: "true", Args: args}
}
