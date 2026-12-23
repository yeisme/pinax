package app

import (
	"path/filepath"
	"strings"

	"github.com/yeisme/pinax/internal/domain"
	"github.com/yeisme/pinax/internal/identity"
)

type monitorRecorder struct{}

func startMonitorRun(_, _ string, _ map[string]string) *monitorRecorder { return &monitorRecorder{} }
func (r *monitorRecorder) BeginStep(_ string, _ map[string]string) func(error) {
	return func(error) {}
}
func (r *monitorRecorder) Finish(_ string, _ error) (string, string) { return "", "" }
func addMonitorProjectionFacts(_ *domain.Projection, _, _ string)    {}
func monitorQueryFacts(kv ...string) map[string]string               { return map[string]string{} }
func defaultString(value, fallback string) string {
	if s := strings.TrimSpace(value); s != "" {
		return s
	}
	return fallback
}
func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
func noteProposalError(code, msg string) *domain.CommandError {
	return cmdErr(code, msg, "")
}
func legacyNoteIDForPath(path string) string {
	return identity.LegacyNoteIDFromPath(path)
}
func pubErrProj(cmd, code, msg, hint string, data any, actions []domain.Action, facts ...string) (domain.Projection, error) {
	ce := cmdErr(code, msg, hint)
	p := domain.NewErrorProjection(cmd, ce)
	p.Data, p.Actions = data, actions
	setNonEmptyFacts(p.Facts, facts...)
	return p, ce
}
func projectBoardConfigRel(project, subproject string) string {
	if strings.TrimSpace(subproject) == "" {
		return filepath.ToSlash(filepath.Join(".pinax", "projects", project, "board.json"))
	}
	return filepath.ToSlash(filepath.Join(".pinax", "projects", project, "subprojects", subproject, "board.json"))
}
