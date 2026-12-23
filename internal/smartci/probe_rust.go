package smartci

func rustProbes() []Probe {
	return []Probe{
		{
			ID:          "rust-test",
			Stack:       StackRust,
			Title:       "Rust tests",
			Description: "Runs cargo test in the crate directory.",
			Select:      selectRustTest,
		},
	}
}

func selectRustTest(f *Facts, tools ToolLookup) Selection {
	cargo := f.FirstBase("Cargo.toml")
	if cargo == "" {
		return Selection{}
	}
	if !tools.Has("cargo") {
		return Selection{Applies: true, Reason: "Cargo.toml detected but cargo is not installed"}
	}
	return Selection{
		Applies: true,
		Command: cmd(DirOf(cargo), "cargo", "test"),
		Reason:  "Cargo.toml detected",
	}
}
