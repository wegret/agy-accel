package hook

type Envelope struct {
	HookEventName  string   `json:"hookEventName"`
	WorkspacePaths []string `json:"workspacePaths"`
	Cwd            string   `json:"cwd"`
}

type InjectOutput struct {
	InjectSteps         []InjectedStep `json:"injectSteps,omitempty"`
	TerminationBehavior string         `json:"terminationBehavior,omitempty"`
}

type InjectedStep struct {
	SystemMessage *SystemMessagePayload `json:"systemMessage,omitempty"`
}

type SystemMessagePayload struct {
	SystemMessage string `json:"systemMessage"`
}
