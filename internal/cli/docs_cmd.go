package cli

import (
	"github.com/spf13/cobra"
	"github.com/yeisme/agentkit/embeddeddocs"
	"github.com/yeisme/pinax"
)

func addDocsCommands(root *cobra.Command, _ commandBuildContext) {
	docsCmd := embeddeddocs.NewDocsCommand("pinax", pinax.DocsStore())
	root.AddCommand(docsCmd)
}
