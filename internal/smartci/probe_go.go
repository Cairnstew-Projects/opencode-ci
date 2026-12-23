package smartci

func goProbes() []Probe {
	return []Probe{
		{
			ID:          "go-test",
			Stack:       StackGo,
			Title:       "Go tests",
			Description: "Runs go test ./... in the module directory.",
			Select:      goProbe([]string{"go", "test", "./..."}),
		},
		{
			ID:          "go-vet",
			Stack:       StackGo,
			Title:       "Go vet",
			Description: "Runs go vet ./... in the module directory.",
			Select:      goProbe([]string{"go", "vet", "./..."}),
		},
	}
}

func goProbe(argv []string) func(*Facts, ToolLookup) Selection {
	return func(f *Facts, tools ToolLookup) Selection {
		if len(detectGo(f)) == 0 {
			return Selection{}
		}
		if !tools.Has("go") {
			return Selection{Applies: true, Reason: "go module detected but go is not installed"}
		}
		manifest := f.FirstNonEmpty("go.mod", "go.work")
		return Selection{
			Applies: true,
			Command: cmd(DirOf(manifest), argv...),
			Reason:  "go module detected",
		}
	}
}
