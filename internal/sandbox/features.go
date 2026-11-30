package sandbox

import (
	"github.com/nao23/mbx/internal/agent"
	"github.com/nao23/mbx/internal/config"
	"github.com/nao23/mbx/internal/feature"
	"github.com/nao23/mbx/internal/mcpgateway"
)

// features returns the agent's and the enabled features' additions, the agent's first, then clone mode's
// (so the clone is there for the rest). repo is the host repository in clone mode, else "". gateway may be nil.
func features(cfg *config.Config, workspace, repo string, gateway *mcpgateway.Registration) []feature.Feature {
	ag, _ := agent.New(cfg)       // checked by validate
	fs, _ := feature.Enabled(cfg) // checked by validate
	out := []feature.Feature{ag.Feature(workspace, gateway)}
	if repo != "" {
		out = append(out, feature.Clone(repo, workspace))
	}
	return append(out, fs...)
}
