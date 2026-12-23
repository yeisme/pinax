package cli

import (
	"bufio"
	"context"
	"fmt"
	"github.com/spf13/cobra"
	"github.com/yeisme/pinax/internal/app"
	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/output"
	"io"
	"os/exec"
	"runtime"
	"strings"
)

func addNoteCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	noteComp, firstNoteComp := noteRefCompletion(vfn), firstNoteRefCompletion(vfn)
	noteCmd := &cobra.Command{Use: "note", Short: "Manage local Markdown notes"}

	noteCreateRun := func(name string) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return renderCommandError(cmd, ctx.outputMode(), "note.new", "argument_required", name+" requires a title", "pinax note "+name+" <title> --vault <vault>")
			}
			vars, parseErr := splitKeyValueVars(*ctx.templateVars)
			if parseErr != nil {
				return renderCommandError(cmd, ctx.outputMode(), "note.new", parseErr.Code, parseErr.Message, parseErr.Hint)
			}
			stdinBody := ""
			if *ctx.noteUseStdin {
				b, err := io.ReadAll(cmd.InOrStdin())
				if err != nil {
					return renderCommandError(cmd, ctx.outputMode(), "note.new", "stdin_read_failed", err.Error(), "Check stdin input and retry")
				}
				stdinBody = string(b)
			}
			project := *ctx.noteProject
			if project == "" {
				project = *ctx.noteGroup
			}
			p, err := ctx.svc.CreateNote(cmd.Context(), app.CreateNoteRequest{VaultPath: *ctx.vaultPath, Title: args[0], Project: project, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Tags: splitCSV(*ctx.noteTags), Template: *ctx.noteTemplate, Vars: vars, Body: *ctx.noteBody, SourcePath: *ctx.noteFrom, StdinBody: stdinBody, Dir: *ctx.noteDir, Slug: *ctx.noteSlug, Status: *ctx.noteStatus, DryRun: *ctx.noteDryRun})
			if err != nil {
				return ctx.renderProjection(cmd, p, err)
			}
			if *ctx.noteOpen && !*ctx.noteDryRun {
				if path := p.Facts["path"]; path != "" {
					ep, editErr := ctx.svc.EditNote(cmd.Context(), app.NoteEditRequest{VaultPath: *ctx.vaultPath, NoteRef: path, Editor: *ctx.noteEditor})
					if editErr != nil {
						return ctx.renderProjection(cmd, ep, editErr)
					}
					p.Facts["opened"] = "true"
					setNonEmptyFacts(p.Facts, "editor", ep.Facts["editor"], "editor_executable", ep.Facts["editor_executable"], "editor_args", ep.Facts["editor_args"])
				}
			}
			return ctx.renderProjection(cmd, p, nil)
		}
	}
	createOpts := []cmdOpt{
		sFlags(sf{ctx.noteProject, "project", "", "Project slug"}, sf{ctx.noteGroup, "group", "", "Group slug; equivalent to project when --project is unset"}, sf{ctx.noteFolder, "folder", "", "Relative folder under the project or notes"}, sf{ctx.noteKind, "kind", "", "Note kind, such as fleeting, reference, project, or daily"}, sf{ctx.noteTags, "tags", "", "Comma-separated tags"}, sf{ctx.noteTemplate, "template", "", "Template name"}, sf{ctx.noteBody, "body", "", "Note body"}, sf{ctx.noteFrom, "from", "", "Read the body from a Markdown file"}, sf{ctx.noteDir, "dir", "", "Target directory under notes/"}, sf{ctx.noteSlug, "slug", "", "Filename slug"}, sf{ctx.noteStatus, "status", "", "frontmatter status"}, sf{ctx.noteEditor, "editor", "", "Editor command; defaults to EDITOR"}),
		bFlags(bf{ctx.noteUseStdin, "stdin", false, "Read the body from stdin"}, bf{ctx.noteDryRun, "dry-run", false, "Preview the plan only; do not write files"}, bf{ctx.noteOpen, "open", false, "Open in an editor after creation"}),
		withFlagComp("template", templateNameCompletion(vfn, "note_template", true)), strArrFlag(ctx.templateVars, "var", "Template variable in key=value format; repeatable"),
	}
	for _, spec := range [][3]string{
		{"new", "Create a local Markdown note", `pinax note new "Research Log" --body body --tags pinax --vault ./my-notes`},
		{"add", "Add a local Markdown note", `pinax note add "Research Log" --body body --tags pinax --vault ./my-notes`},
		{"create", "Create a local Markdown note", `pinax note create "Meeting" --stdin --vault ./my-notes`},
	} {
		c := ctx.cmd(spec[0]+" <title>", spec[1], nil, append([]cmdOpt{withExample(spec[2])}, createOpts...)...)
		c.RunE = noteCreateRun(spec[0])
		noteCmd.AddCommand(c)
	}

	var listPeriod, listUpdatedAfter string
	noteCmd.AddCommand(ctx.cmd("list", "List local notes", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
		group := *ctx.noteGroup
		if group == "" {
			group = *ctx.noteListProject
		}
		return ctx.svc.ListNotesQuery(cmd.Context(), app.NoteListRequest{VaultPath: *ctx.vaultPath, Tags: splitCSV(*ctx.noteListTag), Project: *ctx.noteListProject, Group: group, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteListStatus, CreatedAfter: *ctx.noteListCreatedAfter, UpdatedAfter: listUpdatedAfter, UpdatedBefore: *ctx.noteListUpdatedBefore, Period: listPeriod, Recent: *ctx.noteRecent, Limit: *ctx.noteLimit, Sort: *ctx.noteListSort, PathPrefix: *ctx.noteListPathPrefix, Properties: *ctx.noteListProperties, StrictProperties: *ctx.noteStrictProperties})
	}, sFlags(sf{ctx.noteListTag, "tag", "", "Filter by tag"}, sf{ctx.noteListProject, "project", "", "Filter by project"}, sf{ctx.noteGroup, "group", "", "Filter by group"}, sf{ctx.noteFolder, "folder", "", "Filter by folder"}, sf{ctx.noteKind, "kind", "", "Filter by kind"}, sf{ctx.noteListStatus, "status", "", "Filter by status"}, sf{ctx.noteListCreatedAfter, "created-after", "", "Filter by minimum creation date; format YYYY-MM-DD or RFC3339"}, sf{&listUpdatedAfter, "updated-after", "", "Filter by minimum update date; format YYYY-MM-DD or RFC3339"}, sf{ctx.noteListUpdatedBefore, "updated-before", "", "Filter by maximum update date; format YYYY-MM-DD or RFC3339"}, sf{&listPeriod, "period", "", "Filter by recent period: 5h, daily, weekly, or monthly"}, sf{ctx.noteListSort, "sort", "", "Sort: updated, path, or title"}, sf{ctx.noteListPathPrefix, "path-prefix", "", "Filter by path prefix"}),
		bFlags(bf{ctx.noteRecent, "recent", false, "Sort by recent updates"}, bf{ctx.noteStrictProperties, "strict-properties", false, "Error on unknown properties"}),
		intFlagOpt(ctx.noteLimit, "limit", 0, "Limit the number of results"), strArrFlag(ctx.noteListProperties, "property", "Select properties; repeatable"),
		withStaticFlagComp("status", "status", "active", "done", "inbox", "archived", "paused"), withStaticFlagComp("sort", "sort", "updated", "path", "title"),
		withStaticFlagComp("period", "period", "5h", "daily", "weekly", "monthly"), withStaticFlagComp("limit", "limit", "10", "25", "50", "100")))

	for _, d := range [][2]string{{"tags", "tag"}, {"folders", "folder"}, {"kinds", "kind"}, {"groups", "group"}} {
		name, dim := d[0], d[1]
		listFn := func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.ListDimension(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath}, dim)
		}
		dc := ctx.cmd(name, "List note "+name, listFn)
		dc.AddCommand(ctx.cmd("list", "List note "+name, listFn))
		if dim == "tag" {
			var rDry, rYes, dDry, dYes bool
			dc.AddCommand(
				ctx.cmdN("rename <old> <new>", "Bulk rename a tag", 2, "tag.rename", "tag rename requires old and new", "pinax note tags rename <old> <new> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
					return ctx.svc.BulkTag(cmd.Context(), app.NoteTagBulkRequest{VaultPath: *ctx.vaultPath, Operation: "rename", OldTag: args[0], NewTag: args[1], DryRun: rDry, Yes: rYes})
				}, boolFlagOpt(&rDry, "dry-run", false, "Preview matching notes only; do not write files"), boolFlagOpt(&rYes, "yes", false, "Confirm bulk tag writes")),
				ctx.cmdN("delete <tag>", "Bulk delete a tag", 1, "tag.delete", "tag delete requires a tag", "pinax note tags delete <tag> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
					return ctx.svc.BulkTag(cmd.Context(), app.NoteTagBulkRequest{VaultPath: *ctx.vaultPath, Operation: "delete", OldTag: args[0], DryRun: dDry, Yes: dYes})
				}, boolFlagOpt(&dDry, "dry-run", false, "Preview matching notes only; do not write files"), boolFlagOpt(&dYes, "yes", false, "Confirm bulk tag writes")),
			)
		}
		if dim == "folder" {
			var rDry, rYes bool
			dc.AddCommand(ctx.cmdN("rename <old> <new>", "Bulk rename a folder and move note files", 2, "folder.rename", "folder rename requires old and new", "pinax note folders rename <old> <new> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.BulkFolder(cmd.Context(), app.NoteFolderBulkRequest{VaultPath: *ctx.vaultPath, Operation: "rename", OldFolder: args[0], NewFolder: args[1], DryRun: rDry, Yes: rYes})
			}, boolFlagOpt(&rDry, "dry-run", false, "Preview matching notes and target paths only; do not write files"), boolFlagOpt(&rYes, "yes", false, "Confirm bulk note moves and folder updates")))
		}
		noteCmd.AddCommand(dc)
	}

	var embedAtt string
	var maxEmbedDepth, maxEmbedBytes, maxPreviewBytes int
	previewOpts := []cmdOpt{
		strFlag(&embedAtt, "embed-attachments", "", "Inline attachment preview mode: markdown, text, or none"),
		intFlagOpt(&maxEmbedDepth, "max-embed-depth", 0, "Maximum recursive inline attachment depth; 0 uses the default"),
		intFlagOpt(&maxEmbedBytes, "max-embed-bytes", 0, "Maximum inline bytes per attachment; 0 uses the default"),
		intFlagOpt(&maxPreviewBytes, "max-preview-bytes", 0, "Maximum total preview bytes; 0 uses the default"),
		withStaticFlagComp("embed-attachments", "embed-attachments", "markdown", "text", "none"),
	}
	showOpts := append([]cmdOpt{
		withValidArgs(noteComp), strFlag(ctx.noteView, "view", "", "View: source or rendered"),
		strFlag(ctx.noteDisplay, "display", "", "Information display level: card, detail, context, or body"),
		strFlag(ctx.noteSnapshot, "snapshot", "", "Read rendered snapshot: run id, alias, or latest"),
		boolFlagOpt(ctx.noteRuns, "runs", false, "List render runs for this note"),
		withStaticFlagComp("view", "view", "source", "rendered"), withStaticFlagComp("display", "display", "card", "detail", "context", "body"),
		withFlagComp("snapshot", noteRenderRunCompletion(vfn)),
	}, previewOpts...)
	showRun := func(command, forcedView string) func(*cobra.Command, []string) (domain.Projection, error) {
		return func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			view := *ctx.noteView
			if forcedView != "" {
				view = forcedView
			}
			p, err := ctx.svc.ShowNoteProjection(cmd.Context(), app.ShowNoteRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], View: view, Display: stringFlag(cmd, "display"), Snapshot: *ctx.noteSnapshot, Runs: *ctx.noteRuns, EmbedAttachments: embedAtt, MaxEmbedDepth: maxEmbedDepth, MaxEmbedBytes: maxEmbedBytes, MaxPreviewBytes: maxPreviewBytes})
			p.Command = command
			return p, err
		}
	}
	noteShowCmd := ctx.cmdN("show <note>", "Read a local note", 1, "note.show", "requires a note path, title, or note_id", "pinax note show <note> --vault <vault>", showRun("note.show", ""), append(showOpts, withExample("pinax note show note_01 --vault ./my-notes\npinax note show \"Inbox Note\" --view rendered --vault ./my-notes"))...)
	noteReadCmd := ctx.cmdN("read <note>", "Read a local note", 1, "note.show", "requires a note path, title, or note_id", "pinax note show <note> --vault <vault>", showRun("note.show", ""), showOpts...)
	notePreviewCmd := ctx.cmdN("preview <note>", "Read-only rendered note preview", 1, "note.preview", "requires a note path, title, or note_id", "pinax note show <note> --vault <vault>", showRun("note.preview", "rendered"), append([]cmdOpt{withValidArgs(noteComp)}, previewOpts...)...)
	extendNotePreview(notePreviewCmd, ctx)
	addNoteRefCommands(noteCmd, ctx)

	var linksReq, attReq app.NoteLinkRequest
	var attachReq app.NoteAttachRequest
	editCmd := func(use string) *cobra.Command {
		return ctx.cmdN(use+" <note>", "Open a note in an editor", 1, "note.edit", "note edit requires a note reference", "pinax note edit <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.EditNote(cmd.Context(), app.NoteEditRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Editor: *ctx.noteEditor})
		}, withValidArgs(noteComp), strFlag(ctx.noteEditor, "editor", "", "Editor command; defaults to EDITOR"))
	}
	tagCmd := groupCmd("tag", "Manage note tags")
	for _, op := range []string{"add", "remove", "set"} {
		op := op
		tagCmd.AddCommand(&cobra.Command{Use: op + " <note> <tag>...", Short: "Update note tags", ValidArgsFunction: firstNoteComp, RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 {
				return renderCommandError(cmd, ctx.outputMode(), "note.tag", "argument_required", "note tag requires a note and at least one tag", "pinax note tag "+op+" <note> <tag> --vault <vault>")
			}
			p, err := ctx.svc.TagNote(cmd.Context(), app.NoteTagRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Operation: op, Tags: args[1:]})
			return ctx.renderProjection(cmd, p, err)
		}})
	}

	noteCmd.AddCommand(
		noteShowCmd, noteReadCmd, notePreviewCmd,
		ctx.cmdN("refresh <note>", "Refresh note rendered managed blocks", 1, "note.refresh", "note refresh requires a note reference", "pinax note refresh <note> --rendered --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			if !*ctx.noteRefreshRendered {
				e := &domain.CommandError{Code: "rendered_required", Message: "note refresh currently requires --rendered", Hint: "pinax note refresh <note> --rendered --vault <vault> --yes"}
				p := domain.NewErrorProjection("note.refresh", e)
				p.Actions = []domain.Action{{Name: "help", Command: e.Hint}}
				return p, e
			}
			return ctx.svc.RefreshNoteRendered(cmd.Context(), app.NoteRefreshRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Rendered: *ctx.noteRefreshRendered, Yes: *ctx.yes, SaveRun: *ctx.templateSaveRun, Snapshot: *ctx.noteSnapshot})
		}, withValidArgs(noteComp), boolFlagOpt(ctx.noteRefreshRendered, "rendered", false, "Refresh rendered managed blocks"), strFlag(ctx.templateSaveRun, "save-run", "", "Save a render run alias"), strFlag(ctx.noteSnapshot, "snapshot", "", "Use a historical rendered snapshot"), withFlagComp("snapshot", noteRenderRunCompletion(vfn)), boolFlagOpt(ctx.yes, "yes", false, "Confirm writing back to Markdown")),
		ctx.cmd("links [note]", "List note outgoing links", nil, func(c *cobra.Command) {
			c.RunE = func(cmd *cobra.Command, args []string) error {
				if !linksReq.All && len(args) != 1 {
					return renderCommandError(cmd, ctx.outputMode(), "note.links", "argument_required", "note links requires a note reference unless --all is set", "pinax note links <note> --vault <vault>")
				}
				if linksReq.All && len(args) > 0 {
					return renderCommandError(cmd, ctx.outputMode(), "note.links", "argument_conflict", "note links --all does not accept a note argument", "pinax note links --all --vault <vault>")
				}
				r := linksReq
				r.VaultPath, r.NoteRef = *ctx.vaultPath, optArg(args, 0)
				p, err := ctx.svc.NoteLinks(cmd.Context(), r)
				return ctx.renderProjection(cmd, p, err)
			}
		}, withValidArgs(noteComp), boolFlagOpt(&linksReq.All, "all", false, "List outgoing links for every note in the vault"), boolFlagOpt(&linksReq.BrokenOnly, "broken-only", false, "Only list broken links"), strFlag(&linksReq.Kind, "kind", "", "Filter by link kind: wiki or markdown"), strFlag(&linksReq.Status, "status", "", "Filter by link status: resolved, broken, ambiguous, external, or ignored"), boolFlagOpt(&linksReq.IncludeIgnored, "include-ignored", false, "Include ignored or external links"), intFlagOpt(&linksReq.Limit, "limit", 0, "Maximum links to return"), withStaticFlagComp("kind", "kind", "wiki", "markdown"), withStaticFlagComp("status", "status", "resolved", "broken", "ambiguous", "external", "ignored")),
		ctx.cmdN("backlinks <note>", "List note backlinks", 1, "note.backlinks", "note backlinks requires a note reference", "pinax note backlinks <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.NoteBacklinks(cmd.Context(), app.NoteLinkRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0]})
		}, withValidArgs(noteComp)),
		ctx.vReq("orphans", "List notes with no incoming or outgoing links", ctx.svc.NoteOrphans),
		ctx.cmdN("attach <note> <file>", "Copy a file into the vault and append an attachment reference", 2, "note.attach", "note attach requires a note and source file", "pinax note attach <note> <file> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			r := attachReq
			r.VaultPath, r.NoteRef, r.SourcePath, r.Yes = *ctx.vaultPath, args[0], args[1], *ctx.yes
			return ctx.svc.AttachNoteFile(cmd.Context(), r)
		}, withExample(`pinax note attach "Auth Plan" ./diagram.png --placement note-folder --embed --vault ./my-notes --json`), strFlag(&attachReq.Placement, "placement", "per-note", "Attachment directory policy: per-note, vault-folder, or note-folder"), strFlag(&attachReq.LinkStyle, "link-style", "markdown", "Reference style to write: markdown, wiki, or auto"), boolFlagOpt(&attachReq.Embed, "embed", false, "Write an embed reference"), strFlag(&attachReq.Mode, "mode", "copy", "Source file handling mode: copy, move, or register"), strFlag(&attachReq.Rename, "rename", "", "New filename to use when writing into the vault"), boolFlagOpt(ctx.yes, "yes", false, "Confirm moving the source file"), withStaticFlagComp("placement", "placement", "per-note", "vault-folder", "note-folder"), withStaticFlagComp("link-style", "link-style", "markdown", "wiki", "auto"), withStaticFlagComp("mode", "mode", "copy", "move", "register")),
		ctx.cmdN("attachments <note>", "List note attachment references", 1, "note.attachments", "note attachments requires a note reference", "pinax note attachments <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			r := attReq
			r.VaultPath, r.NoteRef = *ctx.vaultPath, args[0]
			return ctx.svc.NoteAttachments(cmd.Context(), r)
		}, withValidArgs(noteComp), strFlag(&attReq.PathStyle, "path-style", "", "Path display style: vault-relative, note-relative, absolute, markdown, or wiki"), boolFlagOpt(&attReq.IncludePaths, "include-paths", false, "Include display_path in the requested style"), withStaticFlagComp("path-style", "path-style", "vault-relative", "note-relative", "absolute", "markdown", "wiki")),
		editCmd("edit"), editCmd("open"),
		ctx.cmdN("rename <note> <title>", "Rename a note", 2, "note.rename", "note rename requires a note and new title", "pinax note rename <note> <title> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.RenameNote(cmd.Context(), app.NoteMutationRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Title: args[1]})
		}, withValidArgs(firstNoteComp)),
		ctx.cmdN("move <note> <dir>", "Move a note to a directory under notes/", 2, "note.move", "note move requires a note and folder", "pinax note move <note> <dir> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.MoveNote(cmd.Context(), app.NoteMutationRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], TargetDir: args[1]})
		}, withValidArgs(firstNoteComp)),
		ctx.cmdN("archive <note>", "Archive a note", 1, "note.archive", "note archive requires a note", "pinax note archive <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ArchiveNote(cmd.Context(), app.NoteMutationRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0]})
		}, withValidArgs(noteComp)),
		ctx.cmd("delete <note>", "Delete or move to trash", nil, func(c *cobra.Command) {
			c.RunE = func(cmd *cobra.Command, args []string) error {
				if len(args) != 1 {
					return renderCommandError(cmd, ctx.outputMode(), "note.delete", "argument_required", "note delete requires a note", "pinax note delete <note> --vault <vault> --yes")
				}
				yes := *ctx.yes
				if !yes && ctx.outputMode() == "summary" {
					action := "move to trash"
					if *ctx.noteHard {
						action = "permanently delete"
					}
					if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Confirm %s %s? Type y to confirm: ", action, args[0]); err != nil {
						return renderCommandError(cmd, ctx.outputMode(), "note.delete", "confirmation_failed", "Failed to read confirmation input", "Rerun the command and type y, or add --yes")
					}
					sc := bufio.NewScanner(cmd.InOrStdin())
					if !sc.Scan() {
						if sc.Err() != nil {
							return renderCommandError(cmd, ctx.outputMode(), "note.delete", "confirmation_failed", "Failed to read confirmation input", "Rerun the command and type y, or add --yes")
						}
						_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Canceled")
						return nil
					}
					_, _ = fmt.Fprintln(cmd.ErrOrStderr())
					ans := strings.TrimSpace(sc.Text())
					if !strings.EqualFold(ans, "y") && !strings.EqualFold(ans, "yes") && ans != "\u662f" {
						_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Canceled")
						return nil
					}
					yes = true
				}
				p, err := ctx.svc.DeleteNote(cmd.Context(), app.NoteDeleteRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Yes: yes, Hard: *ctx.noteHard})
				return ctx.renderProjection(cmd, p, err)
			}
		}, withValidArgs(noteComp), boolFlagOpt(ctx.yes, "yes", false, "Confirm delete or move to trash"), boolFlagOpt(ctx.noteHard, "hard", false, "Actually delete the file; requires --yes")),
		groupCmd("property", "Manage note frontmatter properties",
			ctx.cmdN("set <note> <property> <value>", "Set a note property", 3, "note.property", "note property set requires note, property, and value", "pinax note property set <note> <property> <value> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.PatchNoteProperty(cmd.Context(), app.NotePropertyRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Operation: "set", Key: args[1], Value: args[2]})
			}, withValidArgs(firstNoteComp)),
			ctx.cmdN("remove <note> <property>", "Remove a note property", 2, "note.property", "note property remove requires note and property", "pinax note property remove <note> <property> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.PatchNoteProperty(cmd.Context(), app.NotePropertyRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Operation: "remove", Key: args[1]})
			}, withValidArgs(firstNoteComp)),
		),
		tagCmd,
		ctx.cmdN("verify <note>", "Append a human verification event to note trust frontmatter", 1, "note.verify", "note verify requires a note reference", "pinax note verify <note> [--actor human:<id>] --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			actor := strings.TrimSpace(*ctx.noteVerifyActor)
			if actor == "" && ctx.configResult != nil {
				if id := strings.TrimSpace(ctx.configResult.Config.Identity); id != "" {
					if strings.Contains(id, ":") {
						actor = id
					} else {
						actor = domain.ActorPrefixHuman + id
					}
				}
			}
			return ctx.svc.NoteVerify(cmd.Context(), app.NoteVerifyRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Actor: actor, Note: *ctx.noteVerifyNote})
		}, withExample(`pinax note verify "Auth Design" --actor human:ye --vault ./my-notes`), withValidArgs(noteComp), strFlag(ctx.noteVerifyActor, "actor", "", "Verification actor, for example human:ye (defaults to the configured identity)"), strFlag(ctx.noteVerifyNote, "note", "", "Optional one-line note recorded with the verification event")),
	)
	root.AddCommand(noteCmd)
}

func extendNotePreview(cmd *cobra.Command, ctx commandBuildContext) {
	legacy := cmd.RunE
	var view, format, display, resolved string
	cmd.Flags().StringVar(&view, "view", "", "Explicit rendered enables the experimental bounded tree contract")
	cmd.Flags().StringVar(&format, "format", "tree", "Rendered output: tree, json, or html")
	cmd.Flags().StringVar(&display, "display", "card", "Rendered depth: card, context, or explicit body")
	cmd.Flags().StringVar(&resolved, "resolved-revision", "", "Previously resolved revision for a floating reference")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("view") && !cmd.Flags().Changed("format") && !cmd.Flags().Changed("resolved-revision") {
			return legacy(cmd, args)
		}
		if view != "rendered" || len(args) != 1 || (format != "tree" && format != "json" && format != "html") {
			return renderCommandError(cmd, ctx.outputMode(), "note.preview.rendered", "render_arguments_invalid", "Use one note reference, --view rendered and --format tree|json|html", "pinax note preview <object-id> --view rendered")
		}
		if format != "tree" && ctx.outputMode() != output.ModeSummary && (format != "json" || ctx.outputMode() != output.ModeJSON) {
			return renderCommandError(cmd, ctx.outputMode(), "note.preview.rendered", "output_mode_conflict", "Use a machine output mode or an explicit format, not both", "")
		}
		p, err := ctx.svc.RenderNote(cmd.Context(), app.RenderNoteRequest{VaultPath: agentVaultPath(ctx), NoteRef: args[0], Display: display, ResolvedRevision: resolved})
		if err != nil {
			return ctx.renderProjection(cmd, p, err)
		}
		if format == "html" {
			return output.RenderRenderedHTML(cmd.OutOrStdout(), p)
		}
		if format == "json" {
			*ctx.jsonMode = true
		}
		return ctx.renderProjection(cmd, p, nil)
	}
}

func addNoteRefCommands(note *cobra.Command, ctx commandBuildContext) {
	var floating, copyRef bool
	var pick int
	var resolved string
	ref := ctx.cmd("ref <note>", "Read a stable note reference (experimental; no vault writes)", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
		p, err := ctx.svc.NoteReference(cmd.Context(), app.NoteRefRequest{VaultPath: agentVaultPath(ctx), NoteRef: args[0], Floating: floating, Pick: pick})
		if err == nil && copyRef && p.Facts["reference_status"] == "resolved" {
			if copyNoteReference(cmd, p.Facts["markdown_link"]+"\n"+p.Facts["wikilink"]+"\n") != nil {
				p.Facts["clipboard_status"], p.Summary = "unavailable", "Clipboard unavailable; manually copy the two printed references."
			} else {
				p.Facts["clipboard_status"] = "copied"
			}
		}
		return p, err
	}, withArgs(cobra.ExactArgs(1)), boolFlagOpt(&floating, "floating", false, "Emit an unpinned reference; retain resolved_revision for later drift checks"),
		boolFlagOpt(&copyRef, "copy", false, "Copy both Markdown and wikilink formats; print them if unavailable"), intFlagOpt(&pick, "pick", 0, "Select a numbered candidate from a bounded ambiguity list"))
	ref.AddCommand(ctx.cmd("resolve <pinax-uri>", "Resolve an exact version or detect caller-pinned floating drift", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
		return ctx.svc.NoteReference(cmd.Context(), app.NoteRefRequest{VaultPath: agentVaultPath(ctx), NoteRef: args[0], ResolvedRevision: resolved})
	}, withArgs(cobra.ExactArgs(1)), strFlag(&resolved, "resolved-revision", "", "Original resolved_revision; never silently advance a floating reference")))
	note.AddCommand(ref)
}

func copyNoteReference(cmd *cobra.Command, value string) error {
	cmds := [][]string{{"wl-copy"}, {"xclip", "-selection", "clipboard"}}
	if runtime.GOOS == "darwin" {
		cmds = [][]string{{"pbcopy"}}
	} else if runtime.GOOS == "windows" {
		cmds = [][]string{{"powershell", "-NoProfile", "-Command", "$input | Set-Clipboard"}}
	}
	for _, args := range cmds {
		if bin, err := exec.LookPath(args[0]); err == nil {
			c := exec.CommandContext(cmd.Context(), bin, args[1:]...)
			c.Stdin = strings.NewReader(value)
			if c.Run() == nil {
				return nil
			}
			return fmt.Errorf("clipboard unavailable")
		}
	}
	return fmt.Errorf("clipboard unavailable")
}

func reviewIndexGroup(ctx commandBuildContext, workflow, page, defaultTmpl, groupShort, flagUsage string) *cobra.Command {
	var tmpl string
	vfn := ctx.vaultFn()
	sub := func(use, short string, fn func(context.Context, app.IndexPageRequest) (domain.Projection, error)) *cobra.Command {
		return ctx.cmd(use, short, func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			p, err := fn(cmd.Context(), app.IndexPageRequest{VaultPath: *ctx.vaultPath, Name: page, Template: tmpl})
			if p.Facts == nil {
				p.Facts = map[string]string{}
			}
			p.Facts["workflow"], p.Facts["page"], p.Facts["template"] = workflow, page, tmpl
			if p.Facts["writes"] == "" {
				if p.Command == "index.page.preview" {
					p.Facts["writes"] = "false"
				} else {
					p.Facts["writes"] = "true"
				}
			}
			return p, err
		}, strFlag(&tmpl, "template", defaultTmpl, flagUsage), withFlagComp("template", templateNameCompletion(vfn, "index_template", true)))
	}
	return groupCmd("index", groupShort,
		sub("preview", "Preview the "+workflow+" review index page", ctx.svc.PreviewIndexPage),
		sub("create", "Create the "+workflow+" review index page", ctx.svc.CreateIndexPage),
		sub("refresh", "Refresh the "+workflow+" review index page managed block", ctx.svc.RefreshIndexPage),
	)
}

func addDraftCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	noteComp := noteRefCompletion(vfn)
	var promoteStatus string
	root.AddCommand(groupCmd("draft", "Manage and review draft inbox workflows",
		ctx.cmd("create <title>", "Create a draft note", nil, func(c *cobra.Command) {
			c.RunE = func(cmd *cobra.Command, args []string) error {
				if len(args) != 1 {
					return renderCommandError(cmd, ctx.outputMode(), "draft.create", "argument_required", "draft create requires a title", "pinax draft create <title> --vault <vault>")
				}
				vars, parseErr := splitKeyValueVars(*ctx.templateVars)
				if parseErr != nil {
					return renderCommandError(cmd, ctx.outputMode(), "draft.create", parseErr.Code, parseErr.Message, parseErr.Hint)
				}
				stdinBody := ""
				if *ctx.noteUseStdin {
					if cmd.Flags().Changed("body") || cmd.Flags().Changed("from") {
						return renderCommandError(cmd, ctx.outputMode(), "draft.create", "note_source_conflict", "Choose one draft body source", "Use only one of --body, --from, or --stdin")
					}
					b, err := io.ReadAll(cmd.InOrStdin())
					if err != nil {
						return renderCommandError(cmd, ctx.outputMode(), "draft.create", "stdin_read_failed", err.Error(), "Check stdin input and retry")
					}
					stdinBody = string(b)
				}
				p, err := ctx.svc.DraftCreate(cmd.Context(), app.CreateNoteRequest{VaultPath: *ctx.vaultPath, Title: args[0], Project: *ctx.noteProject, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Tags: splitCSV(*ctx.noteTags), Template: *ctx.noteTemplate, Vars: vars, Body: *ctx.noteBody, SourcePath: *ctx.noteFrom, StdinBody: stdinBody, Dir: *ctx.noteDir, Slug: *ctx.noteSlug, DryRun: *ctx.noteDryRun})
				return ctx.renderProjection(cmd, p, err)
			}
		}, sFlags(sf{ctx.noteBody, "body", "", "Note body"}, sf{ctx.noteFrom, "from", "", "Read the body from a Markdown file"}, sf{ctx.noteDir, "dir", "", "Target directory under notes/"}, sf{ctx.noteProject, "project", "", "Project slug"}, sf{ctx.noteTags, "tags", "", "Comma-separated tags"}, sf{ctx.noteSlug, "slug", "", "Filename slug"}, sf{ctx.noteFolder, "folder", "", "Relative folder path"}, sf{ctx.noteKind, "kind", "", "kind"}, sf{ctx.noteTemplate, "template", "", "Creation template"}),
			bFlags(bf{ctx.noteUseStdin, "stdin", false, "Read the body from stdin"}, bf{ctx.noteDryRun, "dry-run", false, "Preview the draft creation without modifying files"}, bf{ctx.yes, "yes", false, "Confirm remote draft creation when using --api-url"}),
			strArrFlag(ctx.templateVars, "var", "Template variable in key=value format; repeatable"),
			withFlagComp("project", projectSlugCompletion(vfn)), withFlagComp("folder", folderPathCompletion(vfn)), withStaticFlagComp("kind", "kind", "fleeting", "reference", "project", "daily", "draft"), withFlagComp("template", templateNameCompletion(vfn, "note_template", true))),
		ctx.vReq("list", "List all draft notes", ctx.svc.DraftList),
		ctx.cmdN("show <note>", "Show the specified draft note content", 1, "draft.show", "draft show requires a note reference", "pinax draft show <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DraftShow(cmd.Context(), app.ShowNoteRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], View: *ctx.noteView, Display: *ctx.noteDisplay})
		}, withValidArgs(noteComp), strFlag(ctx.noteView, "view", "source", "View mode: source or rendered"), strFlag(ctx.noteDisplay, "display", "", "Display style: card, detail, context, or body"),
			withStaticFlagComp("view", "view", "source", "rendered"), withStaticFlagComp("display", "display", "card", "detail", "context", "body")),
		ctx.cmdN("promote <note>", "Promote a draft note to active, archived, or discarded", 1, "draft.promote", "draft promote requires a note reference", "pinax draft promote <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DraftPromote(cmd.Context(), app.DraftPromoteRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Status: promoteStatus, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Yes: *ctx.yes, DryRun: *ctx.noteDryRun})
		}, withValidArgs(noteComp), sFlags(sf{&promoteStatus, "status", "active", "Target status: active, archived, or discarded"}, sf{ctx.noteFolder, "folder", "", "Target relative folder"}, sf{ctx.noteKind, "kind", "", "Target kind"}), bFlags(bf{ctx.yes, "yes", false, "Confirm the status transition"}, bf{ctx.noteDryRun, "dry-run", false, "Preview the status transition without modifying files"}), withStaticFlagComp("status", "status", "active", "archived", "discarded"), withFlagComp("folder", folderPathCompletion(vfn)), withStaticFlagComp("kind", "kind", "fleeting", "reference", "project", "daily", "draft")),
		ctx.cmdN("archive <note>", "Archive a draft", 1, "draft.archive", "draft archive requires a note reference", "pinax draft archive <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DraftArchive(cmd.Context(), app.NoteMutationRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Yes: *ctx.yes, DryRun: *ctx.noteDryRun})
		}, withValidArgs(noteComp), boolFlagOpt(ctx.yes, "yes", false, "Confirm archive"), boolFlagOpt(ctx.noteDryRun, "dry-run", false, "Preview the archive plan only")),
		ctx.cmdN("discard <note>", "Discard a draft", 1, "draft.discard", "draft discard requires a note reference", "pinax draft discard <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DraftDiscard(cmd.Context(), app.NoteMutationRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Yes: *ctx.yes, DryRun: *ctx.noteDryRun})
		}, withValidArgs(noteComp), boolFlagOpt(ctx.yes, "yes", false, "Confirm discard"), boolFlagOpt(ctx.noteDryRun, "dry-run", false, "Preview the discard plan only")),
		reviewIndexGroup(ctx, "draft", "drafts", "index.drafts", "Draft review index page workflow", "Custom review index page template"),
	))
}

func addInboxCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	noteComp := noteRefCompletion(vfn)
	var operationID, idempotencyKey, promoteTo string
	var revReq app.InboxReviewRequest

	root.AddCommand(groupCmd("inbox", "Manage inbox capture and triage workflows",
		ctx.cmd("capture <title>", "Quickly capture an inbox note", nil, func(c *cobra.Command) {
			c.Flags().Bool("stdin", false, "Read the body from stdin; cannot be combined with --body")
			c.RunE = func(cmd *cobra.Command, args []string) error {
				if len(args) != 1 {
					return renderCommandError(cmd, ctx.outputMode(), "inbox.capture", "argument_required", "inbox capture requires a title", "pinax inbox capture <title> --vault <vault>")
				}
				if operationID != "" || idempotencyKey != "" {
					return renderCommandError(cmd, ctx.outputMode(), "inbox.capture", "remote_only_flag", "--operation-id/--idempotency-key require a remote mutation (--api-url); local capture has no operation ledger", "pinax inbox capture <title> --vault <vault> --api-url <url> --operation-id <id>")
				}
				body, inputErr := inboxCaptureBody(cmd)
				if inputErr != nil {
					return ctx.renderProjection(cmd, domain.NewErrorProjection("inbox.capture", inputErr), inputErr)
				}
				p, err := ctx.svc.InboxCapture(cmd.Context(), app.CreateNoteRequest{VaultPath: *ctx.vaultPath, Title: args[0], Tags: splitCSV(*ctx.noteTags), Body: body, Slug: *ctx.noteSlug, DryRun: *ctx.noteDryRun})
				return ctx.renderProjection(cmd, p, err)
			}
		}, sFlags(sf{ctx.noteBody, "body", "", "Note body"}, sf{ctx.noteTags, "tags", "", "Comma-separated tags"}, sf{ctx.noteSlug, "slug", "", "Filename slug"}, sf{&operationID, "operation-id", "", "Reuse an operation ID for a remote mutation retry"}, sf{&idempotencyKey, "idempotency-key", "", "Reuse an idempotency key for a remote mutation retry"}),
			bFlags(bf{ctx.noteDryRun, "dry-run", false, "Preview the capture without modifying files"}, bf{ctx.yes, "yes", false, "Confirm remote capture when using --api-url"})),
		ctx.vReq("list", "List inbox notes", ctx.svc.InboxList),
		ctx.cmdN("triage <note>", "Triage an inbox note into a project and folder", 1, "inbox.triage", "inbox triage requires a note reference", "pinax inbox triage <note> --group <group> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.InboxTriage(cmd.Context(), app.InboxTriageRequest{Yes: *ctx.yes, DryRun: *ctx.noteDryRun, VaultPath: *ctx.vaultPath, NoteRef: args[0], Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Status: *ctx.noteStatus})
		}, withValidArgs(noteComp), sFlags(sf{ctx.noteGroup, "group", "", "Target group or project slug"}, sf{ctx.noteFolder, "folder", "", "Target relative folder"}, sf{ctx.noteKind, "kind", "", "Target kind"}, sf{ctx.noteStatus, "status", "", "Target status"}), bFlags(bf{ctx.yes, "yes", false, "Confirm moving a discarded item to trash"}, bf{ctx.noteDryRun, "dry-run", false, "Preview triage without modifying files"}), withFlagComp("group", projectSlugCompletion(vfn)), withFlagComp("folder", folderPathCompletion(vfn)), withStaticFlagComp("kind", "kind", "fleeting", "reference", "project", "daily", "inbox"), withStaticFlagComp("status", "status", "active", "draft", "inbox", "archived", "discarded")),
		ctx.cmdN("show <note>", "Show the specified inbox note content", 1, "inbox.show", "inbox show requires a note reference", "pinax inbox show <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.InboxShow(cmd.Context(), app.ShowNoteRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], View: *ctx.noteView, Display: *ctx.noteDisplay})
		}, withValidArgs(noteComp), strFlag(ctx.noteView, "view", "source", "View mode: source or rendered"), strFlag(ctx.noteDisplay, "display", "", "Display style: card, detail, context, or body"),
			withStaticFlagComp("view", "view", "source", "rendered"), withStaticFlagComp("display", "display", "card", "detail", "context", "body")),
		ctx.cmdN("promote <note>", "Promote an inbox note to draft or active status", 1, "inbox.promote", "inbox promote requires a note reference", "pinax inbox promote <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.InboxPromote(cmd.Context(), app.InboxPromoteRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], To: promoteTo, Group: *ctx.noteGroup, Folder: *ctx.noteFolder, Kind: *ctx.noteKind, Yes: *ctx.yes, DryRun: *ctx.noteDryRun})
		}, withValidArgs(noteComp), sFlags(sf{&promoteTo, "to", "active", "Target status: draft or active"}, sf{ctx.noteGroup, "group", "", "Target group or project slug"}, sf{ctx.noteFolder, "folder", "", "Target relative folder"}, sf{ctx.noteKind, "kind", "", "Target kind"}), bFlags(bf{ctx.yes, "yes", false, "Confirm the status transition"}, bf{ctx.noteDryRun, "dry-run", false, "Preview the transition plan without modifying files"}), withStaticFlagComp("to", "status", "draft", "active"), withFlagComp("group", projectSlugCompletion(vfn)), withFlagComp("folder", folderPathCompletion(vfn)), withStaticFlagComp("kind", "kind", "fleeting", "reference", "project", "daily", "inbox")),
		ctx.cmdN("discard <note>", "Discard an inbox note", 1, "inbox.discard", "inbox discard requires a note reference", "pinax inbox discard <note> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.InboxDiscard(cmd.Context(), app.NoteMutationRequest{VaultPath: *ctx.vaultPath, NoteRef: args[0], Yes: *ctx.yes, DryRun: *ctx.noteDryRun})
		}, withValidArgs(noteComp), boolFlagOpt(ctx.yes, "yes", false, "Confirm discard"), boolFlagOpt(ctx.noteDryRun, "dry-run", false, "Preview the discard plan only")),
		reviewIndexGroup(ctx, "inbox", "inbox", "index.inbox", "Inbox review index page workflow", "Custom inbox index page template"),
		ctx.cmd("review", "Preview a small read-only batch of inbox and unclassified index notes", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			r := revReq
			r.VaultPath = *ctx.vaultPath
			return ctx.svc.InboxReview(cmd.Context(), r)
		}, withArgs(cobra.NoArgs), intFlagOpt(&revReq.Limit, "limit", 5, "Batch size, from 1 to 20"), strFlag(&revReq.After, "after", "", "Continue after a note reference from the current pending list; omit after changes")),
	))
}

func inboxCaptureBody(cmd *cobra.Command) (string, *domain.CommandError) {
	if !boolFlag(cmd, "stdin") {
		return stringFlag(cmd, "body"), nil
	}
	if cmd.Flags().Changed("body") {
		return "", &domain.CommandError{Code: "note_source_conflict", Message: "Choose one body source", Hint: "Use either --stdin or --body"}
	}
	body, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", &domain.CommandError{Code: "stdin_read_failed", Message: "Could not read the note body", Hint: "Check stdin input before retrying"}
	}
	if len(body) == 0 {
		return "", &domain.CommandError{Code: "stdin_empty", Message: "No note content received on stdin", Hint: "Provide content on stdin or omit --stdin for a title-only note"}
	}
	return string(body), nil
}

func addDimensionRootCommands(root *cobra.Command, ctx commandBuildContext) {
	for _, dim := range []string{"tag", "kind", "group"} {
		dim := dim
		c := groupCmd(dim, "List "+dim+" organization views",
			ctx.cmd("list", "List "+dim+" counts", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.ListDimension(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath}, dim)
			}))
		c.Hidden = true
		root.AddCommand(c)
	}
}

func addTemplateCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	tmplAllComp := templateNameCompletion(vfn, "", true)
	var templatePack, templateUseCase, templateIntent string
	renderVarsOpts := []cmdOpt{
		withValidArgs(tmplAllComp), strFlag(ctx.title, "title", "", "Template title"), strFlag(ctx.noteProject, "project", "", "Project slug"),
		strFlag(ctx.noteTags, "tags", "", "Comma-separated tags"), strArrFlag(ctx.templateVars, "var", "Template variable in key=value format; repeatable"),
		withFlagComp("var", templateVarCompletion(vfn)),
	}
	withVarsCmd := func(use, short, command, example, hint string, fn func(context.Context, app.TemplateRequest) (domain.Projection, error), extra ...cmdOpt) *cobra.Command {
		return ctx.cmd(use, short, nil, append(append([]cmdOpt{withExample(example)}, renderVarsOpts...), append(extra, func(c *cobra.Command) {
			c.RunE = func(cmd *cobra.Command, args []string) error {
				if len(args) != 1 {
					return renderCommandError(cmd, ctx.outputMode(), command, "argument_required", "template "+cmd.Name()+" requires a template name", hint)
				}
				vars, parseErr := splitKeyValueVars(*ctx.templateVars)
				if parseErr != nil {
					return renderCommandError(cmd, ctx.outputMode(), command, parseErr.Code, parseErr.Message, parseErr.Hint)
				}
				p, err := fn(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Name: args[0], Title: *ctx.title, Project: *ctx.noteProject, Tags: splitCSV(*ctx.noteTags), Vars: vars, SaveRun: *ctx.templateSaveRun, Run: *ctx.templateRun})
				return ctx.renderProjection(cmd, p, err)
			}
		})...)...)
	}
	tmplCmd := groupCmd("template", "Manage Markdown templates",
		ctx.cmd("create <name>", "Create a Markdown template", nil,
			withExample("pinax template create \"Video Study\" --vault ./my-notes\npinax template create meeting --from ./meeting.md --vault ./my-notes\npinax template create daily-review --body \"# {{date}}\" --vault ./my-notes\npinax template create weekly --engine go-template --body \"# {{ .Title }}\" --vault ./my-notes"),
			strFlag(ctx.templateSourcePath, "from", "", "Create the template from a Markdown file"), strFlag(ctx.templateBody, "body", "", "Create the template body from a command argument"),
			boolFlagOpt(ctx.templateUseStdin, "stdin", false, "Read the template body from stdin"), boolFlagOpt(ctx.templateOverwrite, "overwrite", false, "Overwrite an existing template"),
			strFlag(ctx.templateEngine, "engine", "", "Template engine: simple or go-template"), withStaticFlagComp("engine", "engine", "simple", "go-template"),
			func(c *cobra.Command) {
				c.RunE = func(cmd *cobra.Command, args []string) error {
					if len(args) != 1 {
						return renderCommandError(cmd, ctx.outputMode(), "template.create", "argument_required", "template create requires a template name", "pinax template create <name> --vault <vault>")
					}
					body := *ctx.templateBody
					if *ctx.templateUseStdin {
						b, err := io.ReadAll(cmd.InOrStdin())
						if err != nil {
							return renderCommandError(cmd, ctx.outputMode(), "template.create", "stdin_read_failed", err.Error(), "Check stdin input and retry")
						}
						body = string(b)
					}
					p, err := ctx.svc.CreateTemplate(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Name: args[0], SourcePath: *ctx.templateSourcePath, Body: body, UseStdin: *ctx.templateUseStdin, Overwrite: *ctx.templateOverwrite, Engine: *ctx.templateEngine})
					return ctx.renderProjection(cmd, p, err)
				}
			}),
		ctx.vReq("init", "Initialize built-in templates", ctx.svc.InitTemplates),
		ctx.cmd("list", "List templates", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.ListTemplateCatalog(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Pack: templatePack, UseCase: templateUseCase})
		}, strFlag(&templatePack, "pack", "", "Filter by template pack, such as starter"), strFlag(&templateUseCase, "use-case", "", "Filter templates by use case")),
		ctx.cmd("recommend", "Recommend local templates by intent", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.RecommendTemplate(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Intent: templateIntent})
		}, strFlag(&templateIntent, "intent", "", "Local recommendation intent, such as meeting")),
		ctx.cmdN("show <name>", "Read a template", 1, "template.show", "template show requires a template name", "pinax template show <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ShowTemplate(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Name: args[0]})
		}, withExample("pinax template show mermaid --vault ./my-notes")),
		ctx.cmdN("inspect <name>", "Check template metadata and engine", 1, "template.inspect", "template inspect requires a template name", "pinax template inspect <name> --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.InspectTemplate(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Name: args[0], Runs: *ctx.templateRuns})
		}, withExample("pinax template inspect meeting --vault ./my-notes --json"), withValidArgs(tmplAllComp), boolFlagOpt(ctx.templateRuns, "runs", false, "List template render runs")),
		withVarsCmd("validate <name>", "Validate a template", "template.validate", "pinax template validate meeting --vault ./my-notes --json", "pinax template validate <name> --vault <vault>", ctx.svc.ValidateTemplate),
		ctx.cmdN("delete <name>", "Delete a custom template", 1, "template.delete", "template delete requires a template name", "pinax template delete <name> --vault <vault> --yes", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.DeleteTemplate(cmd.Context(), app.TemplateRequest{VaultPath: *ctx.vaultPath, Name: args[0], Yes: *ctx.yes})
		}, withExample("pinax template delete meeting --vault ./my-notes --yes"), withValidArgs(templateNameCompletion(vfn, "", false)), boolFlagOpt(ctx.yes, "yes", false, "Confirm template deletion")),
		withVarsCmd("render <name>", "Render a template", "template.render", `pinax template render mermaid --title "Architecture" --project research --tags pinax,sync --vault ./my-notes`, "pinax template render <name> --title <title> --vault <vault>", ctx.svc.RenderTemplate,
			strFlag(ctx.templateSaveRun, "save-run", "", "Save a render run alias"), strFlag(ctx.templateRun, "run", "", "Reuse parameters from a historical render run"), withFlagComp("run", templateRenderRunCompletion(vfn))),
		withVarsCmd("preview <name>", "Preview template render output", "template.preview", `pinax template preview meeting --title "Client Meeting" --vault ./my-notes --json`, "pinax template preview <name> --title <title> --vault <vault>", ctx.svc.PreviewTemplate),
		groupCmd("runs", "Maintain template render runs",
			ctx.cmdN("prune <template>", "Prune template render runs", 1, "template.runs.prune", "template runs prune requires a template name", "pinax template runs prune <template> --keep 20 --dry-run --vault <vault>", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
				return ctx.svc.PruneTemplateRuns(cmd.Context(), app.RenderRunRequest{VaultPath: *ctx.vaultPath, Template: args[0], Keep: *ctx.renderKeep, DryRun: *ctx.renderDryRun, Yes: *ctx.yes})
			}, intFlagOpt(ctx.renderKeep, "keep", 20, "Keep the most recent n runs"), boolFlagOpt(ctx.renderDryRun, "dry-run", true, "Preview the deletion plan only"), boolFlagOpt(ctx.yes, "yes", false, "Confirm deleting old runs")),
			ctx.cmd("repair", "Rebuild the render run index", func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
				return ctx.svc.RepairTemplateRuns(cmd.Context(), app.RenderRunRequest{VaultPath: *ctx.vaultPath})
			}),
		),
	)
	tmplCmd.Long = "Manage local Markdown templates. Preview and inspect commands are read-only; template-backed note creation writes only the target note metadata/body through the Pinax service."
	root.AddCommand(tmplCmd)
}

func addAssetCommands(root *cobra.Command, ctx commandBuildContext) {
	vfn := ctx.vaultFn()
	assetComp, noteComp := assetRefCompletion(vfn), noteRefCompletion(vfn)
	var (
		showPathStyle, showContextNote, linkNote, previewAs, previewContextNote, addDBRef, addDBSHA256 string
		showIncludePaths, addRegister, movePlan, removePlan, repairPlan                                bool
		previewMaxBytes                                                                                int
	)
	planOnlyCmd := func(use, short, command, flagUsage string, args cobra.PositionalArgs, flag *bool, fn func(*cobra.Command, []string) (domain.Projection, error), extra ...cmdOpt) *cobra.Command {
		return ctx.cmd(use, short, func(cmd *cobra.Command, a []string) (domain.Projection, error) {
			if !*flag {
				e := &domain.CommandError{Code: "approval_required", Message: "asset " + cmd.Name() + " currently supports only --plan", Hint: "Rerun with --plan"}
				return domain.NewErrorProjection(command, e), e
			}
			return fn(cmd, a)
		}, append([]cmdOpt{withArgs(args), boolFlagOpt(flag, "plan", false, flagUsage)}, extra...)...)
	}
	assetCmd := groupCmd("asset", "Manage vault media and binary assets",
		ctx.cmd("add <file>", "Add a file to the vault asset manifest", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetAdd(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Source: args[0], Register: addRegister, DrivebridgeRef: addDBRef, DrivebridgeSHA256: addDBSHA256})
		}, withArgs(cobra.ExactArgs(1)), boolFlagOpt(&addRegister, "register", false, "Register the file in place inside the vault instead of copying it into assets/"), strFlag(&addDBRef, "drivebridge-ref", "", "Pinned drivebridge://<space>/<file-id>@<version> reference (metadata only; no payload bytes)"), strFlag(&addDBSHA256, "drivebridge-sha256", "", "Expected sha256 for the pinned DriveBridge reference")),
		ctx.cmd("consume-drivebridge <asset>", "Verify and land an asset's pinned DriveBridge reference", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.ConsumeDrivebridgeAsset(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0]})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(assetComp)),
		ctx.vReq("list", "List vault assets", ctx.svc.AssetList),
		ctx.cmd("show <asset>", "Show asset details", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetShow(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0], PathStyle: showPathStyle, ContextNote: showContextNote, IncludePaths: showIncludePaths})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(assetComp), strFlag(&showPathStyle, "path-style", "", "Path display style: vault-relative, note-relative, absolute, markdown, or wiki"), strFlag(&showContextNote, "context-note", "", "Context note for path display"), boolFlagOpt(&showIncludePaths, "include-paths", false, "Include display_path in the requested style"), withStaticFlagComp("path-style", "path-style", "vault-relative", "note-relative", "absolute", "markdown", "wiki"), withFlagComp("context-note", noteComp)),
		ctx.cmd("link <asset>", "Generate a plan to link an asset to a note", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetLink(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0], ContextNote: linkNote})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(assetComp), strFlag(&linkNote, "note", "", "Target note to link to"), withFlagComp("note", noteComp)),
		ctx.cmd("backlinks <asset>", "List notes referencing the asset", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetBacklinks(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0]})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(assetComp)),
		planOnlyCmd("move <asset> <target>", "Generate an asset move and reference rewrite plan", "asset.move", "Only generate the move and reference rewrite plan; do not write the vault", cobra.ExactArgs(2), &movePlan, func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetMovePlan(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0], Target: args[1]})
		}, withValidArgs(assetComp)),
		planOnlyCmd("remove <asset>", "Generate an asset removal or reference review plan", "asset.remove", "Only generate the removal or reference review plan; do not write the vault", cobra.ExactArgs(1), &removePlan, func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetRemovePlan(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0]})
		}, withValidArgs(assetComp)),
		ctx.vReq("orphans", "List assets with no note references", ctx.svc.AssetOrphans),
		ctx.vReq("missing", "List asset references pointing to missing files", ctx.svc.AssetMissing),
		planOnlyCmd("repair", "Generate an asset repair plan", "asset.repair", "Only generate the repair plan; do not write the vault", nil, &repairPlan, func(cmd *cobra.Command, _ []string) (domain.Projection, error) {
			return ctx.svc.AssetRepairPlan(cmd.Context(), app.VaultRequest{VaultPath: *ctx.vaultPath})
		}),
		ctx.cmd("preview <asset>", "Read-only preview for a single asset", func(cmd *cobra.Command, args []string) (domain.Projection, error) {
			return ctx.svc.AssetPreview(cmd.Context(), app.AssetRequest{VaultPath: *ctx.vaultPath, Ref: args[0], PreviewAs: previewAs, ContextNote: previewContextNote, MaxPreviewBytes: previewMaxBytes})
		}, withArgs(cobra.ExactArgs(1)), withValidArgs(assetComp), strFlag(&previewAs, "as", "markdown", "Preview mode: markdown or text"), strFlag(&previewContextNote, "context-note", "", "Context note for path display"), intFlagOpt(&previewMaxBytes, "max-preview-bytes", 0, "Maximum preview bytes; 0 uses the default"), withStaticFlagComp("as", "as", "markdown", "text"), withFlagComp("context-note", noteComp)),
		ctx.vReq("verify", "Validate file hashes in the asset manifest", ctx.svc.AssetVerify),
	)
	assetCmd.Long = "Manage images, documents, and binary assets in a Pinax vault. Metadata is written by the CLI/service; do not hand-edit .pinax/assets/manifest.json."
	assetCmd.Example = "pinax asset add ./diagram.png --vault ./my-notes --json\npinax asset list --vault ./my-notes --agent\npinax asset show diagram.png --vault ./my-notes --json\npinax asset link diagram.png --note \"Auth Plan\" --vault ./my-notes --json\npinax asset backlinks diagram.png --vault ./my-notes --json\npinax asset missing --vault ./my-notes --json\npinax asset repair --plan --vault ./my-notes --json\npinax asset verify --vault ./my-notes --json"
	root.AddCommand(assetCmd)
}
