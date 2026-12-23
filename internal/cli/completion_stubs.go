package cli

import (
	"strings"

	"github.com/spf13/cobra"
)

type completionFunc = func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective)

func noCompletion(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveNoFileComp
}
func staticCompletion(_ string, values ...string) completionFunc {
	return func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return values, cobra.ShellCompDirectiveNoFileComp
	}
}
func vaultFlagCompletion(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveFilterDirs
}
func projectSlugCompletion(func() string) completionFunc                { return noCompletion }
func projectThenSubprojectCompletion(func() string) completionFunc      { return noCompletion }
func noteRefCompletion(func() string) completionFunc                    { return noCompletion }
func firstNoteRefCompletion(func() string) completionFunc               { return noCompletion }
func noteRenderRunCompletion(func() string) completionFunc              { return noCompletion }
func templateRenderRunCompletion(func() string) completionFunc          { return noCompletion }
func folderPathCompletion(func() string) completionFunc                 { return noCompletion }
func templateNameCompletion(func() string, string, bool) completionFunc { return noCompletion }
func templateVarCompletion(func() string) completionFunc                { return noCompletion }
func assetRefCompletion(func() string) completionFunc                   { return noCompletion }
func promptAssetCompletion(func() string) completionFunc                { return noCompletion }
func savedViewCompletion(func() string) completionFunc                  { return noCompletion }
func journalDateCompletion(string, func() string) completionFunc        { return noCompletion }
func filterCompletionItems(items []string, prefix string) []string {
	if prefix == "" {
		return items
	}
	var out []string
	for _, it := range items {
		if strings.HasPrefix(it, prefix) {
			out = append(out, it)
		}
	}
	return out
}
func agentVaultPath(ctx commandBuildContext) string {
	if ctx.vaultPath != nil {
		if s := strings.TrimSpace(*ctx.vaultPath); s != "" {
			return s
		}
	}
	return "."
}
