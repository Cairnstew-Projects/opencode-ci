package smartci

func nixProbes() []Probe {
	return []Probe{
		{
			ID:          "nix-flake-check",
			Stack:       StackNix,
			Title:       "Nix flake check",
			Description: "Evaluates the flake and its checks without building (nix flake check --no-build).",
			Select:      selectNixFlakeCheck,
		},
	}
}

func selectNixFlakeCheck(f *Facts, tools ToolLookup) Selection {
	flake := f.FirstBase("flake.nix")
	if flake == "" {
		return Selection{}
	}
	if !tools.Has("nix") {
		return Selection{
			Applies: true,
			Reason:  "flake.nix detected but nix is not installed",
		}
	}
	return Selection{
		Applies: true,
		Command: cmd(DirOf(flake), "nix", "flake", "check", "--no-build"),
		Reason:  "flake.nix detected",
	}
}
