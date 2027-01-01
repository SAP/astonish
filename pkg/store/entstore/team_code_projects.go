package entstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"

	teament "github.com/SAP/astonish/ent/team"
	teamcodeenvversion "github.com/SAP/astonish/ent/team/codeenvversion"
	teamcodeproject "github.com/SAP/astonish/ent/team/codeproject"
	teamcodesessionbinding "github.com/SAP/astonish/ent/team/codesessionbinding"
	"github.com/SAP/astonish/pkg/store"
	"github.com/google/uuid"
)

// teamCodeProjectStore implements store.CodeProjectStore on the team DB.
type teamCodeProjectStore struct{ client *teament.Client }

var _ store.CodeProjectStore = (*teamCodeProjectStore)(nil)

// codeProjectUUID parses a project ID; malformed IDs cannot exist, so they
// map to ErrCodeProjectNotFound.
func codeProjectUUID(id string) (uuid.UUID, error) {
	u, err := uuid.Parse(strings.TrimSpace(id))
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: invalid project id %q", store.ErrCodeProjectNotFound, id)
	}
	return u, nil
}

func codePublishStateToMap(st store.CodePublishState) (map[string]any, error) {
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("marshal publish state: %w", err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unmarshal publish state: %w", err)
	}
	return out, nil
}

func codeSetupStateToMap(st store.CodeSetupState) (map[string]any, error) {
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("marshal setup state: %w", err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unmarshal setup state: %w", err)
	}
	return out, nil
}

func codeSetupStateFromMap(m map[string]any) store.CodeSetupState {
	var st store.CodeSetupState
	if len(m) == 0 {
		return st
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	return st
}

func codeResourcesToMap(r store.CodeResources) map[string]any {
	out := map[string]any{}
	if r.MemoryMiB > 0 {
		out["memoryMiB"] = r.MemoryMiB
	}
	if r.CPUs > 0 {
		out["cpus"] = r.CPUs
	}
	return out
}

func codeResourcesFromMap(m map[string]any) store.CodeResources {
	var r store.CodeResources
	if len(m) == 0 {
		return r
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return r
	}
	_ = json.Unmarshal(raw, &r)
	return r
}

func codeSecretRequirementsToMaps(reqs []store.CodeSecretRequirement) ([]map[string]any, error) {
	out := []map[string]any{}
	if len(reqs) == 0 {
		return out, nil
	}
	raw, err := json.Marshal(reqs)
	if err != nil {
		return nil, fmt.Errorf("marshal secret requirements: %w", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unmarshal secret requirements: %w", err)
	}
	return out, nil
}

func codeSecretRequirementsFromMaps(m []map[string]any) []store.CodeSecretRequirement {
	if len(m) == 0 {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out []store.CodeSecretRequirement
	_ = json.Unmarshal(raw, &out)
	return out
}

func codeProcessConfigToMap(c store.CodeProcessConfig) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(c.ArtifactsBase) != "" {
		out["artifactsBase"] = c.ArtifactsBase
	}
	if strings.TrimSpace(c.PackID) != "" {
		out["packId"] = c.PackID
	}
	if len(c.PackIDs) > 0 {
		ids := make([]any, 0, len(c.PackIDs))
		for _, id := range c.PackIDs {
			ids = append(ids, id)
		}
		out["packIds"] = ids
	}
	return out
}

func codeProcessConfigFromMap(m map[string]any) store.CodeProcessConfig {
	var c store.CodeProcessConfig
	if len(m) == 0 {
		return c
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return c
	}
	_ = json.Unmarshal(raw, &c)
	return c
}

func codePublishStateFromMap(m map[string]any) store.CodePublishState {
	var st store.CodePublishState
	if len(m) == 0 {
		return st
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(raw, &st)
	return st
}

// codeLegacyAwaitingMerge is a status value the removed onboarding PR gate
// wrote; it is no longer in the enum but may linger in dev databases.
const codeLegacyAwaitingMerge teamcodeproject.Status = "awaiting_merge"

func codeProjectStatus(s store.CodeProjectStatus) teamcodeproject.Status {
	if s == "" {
		return teamcodeproject.StatusPublishing
	}
	return teamcodeproject.Status(s)
}

func codeProjectSource(s store.CodeProjectSource) teamcodeproject.Source {
	if s == "" {
		return teamcodeproject.SourcePublish
	}
	return teamcodeproject.Source(s)
}

func fillCodeProject(p *store.CodeProject, row *teament.CodeProject) {
	p.ID = row.ID.String()
	p.Slug = row.Slug
	p.Name = row.Name
	p.RepoOwner = row.RepoOwner
	p.RepoName = row.RepoName
	p.RepoURL = row.RepoURL
	p.CloneURL = row.CloneURL
	p.DefaultBranch = row.DefaultBranch
	p.Private = row.Private
	p.CurrentEnv = row.CurrentEnv
	p.Status = store.CodeProjectStatus(row.Status)
	if row.Status == codeLegacyAwaitingMerge {
		// Dev rows left by the removed onboarding PR gate load as ready.
		p.Status = store.CodeProjectReady
	}
	p.Publish = codePublishStateFromMap(row.PublishState)
	p.Setup = codeSetupStateFromMap(row.SetupState)
	p.Process = codeProcessConfigFromMap(row.ProcessConfig)
	p.Resources = codeResourcesFromMap(row.Resources)
	p.SecretRequirements = codeSecretRequirementsFromMaps(row.SecretRequirements)
	p.Source = store.CodeProjectSource(row.Source)
	if p.Source == "" {
		p.Source = store.CodeSourcePublish
	}
	p.RemoteSHA = row.RemoteSha
	p.CheckedAt = row.CheckedAt
	p.OriginSessionID = row.OriginSessionID
	p.CreatedBy = row.CreatedBy
	p.CreatedAt = row.CreatedAt
	p.UpdatedAt = row.UpdatedAt
}

func (s *teamCodeProjectStore) CreateProject(ctx context.Context, p *store.CodeProject) error {
	if p == nil {
		return fmt.Errorf("code project is nil")
	}
	id := uuid.New()
	if strings.TrimSpace(p.ID) != "" {
		parsed, err := uuid.Parse(strings.TrimSpace(p.ID))
		if err != nil {
			return fmt.Errorf("invalid project id %q: %w", p.ID, err)
		}
		id = parsed
	}
	state, err := codePublishStateToMap(p.Publish)
	if err != nil {
		return err
	}
	setup, err := codeSetupStateToMap(p.Setup)
	if err != nil {
		return err
	}
	secrets, err := codeSecretRequirementsToMaps(p.SecretRequirements)
	if err != nil {
		return err
	}
	branch := p.DefaultBranch
	if branch == "" {
		branch = "main"
	}
	if err := teamcodeproject.StatusValidator(codeProjectStatus(p.Status)); err != nil {
		return err
	}
	if err := teamcodeproject.SourceValidator(codeProjectSource(p.Source)); err != nil {
		return err
	}
	row, err := s.client.CodeProject.Create().
		SetID(id).
		SetSlug(p.Slug).
		SetName(p.Name).
		SetRepoOwner(p.RepoOwner).
		SetRepoName(p.RepoName).
		SetRepoURL(p.RepoURL).
		SetCloneURL(p.CloneURL).
		SetDefaultBranch(branch).
		SetPrivate(p.Private).
		SetCurrentEnv(p.CurrentEnv).
		SetPublishState(state).
		SetSetupState(setup).
		SetResources(codeResourcesToMap(p.Resources)).
		SetSecretRequirements(secrets).
		SetProcessConfig(codeProcessConfigToMap(p.Process)).
		SetStatus(codeProjectStatus(p.Status)).
		SetSource(codeProjectSource(p.Source)).
		SetRemoteSha(p.RemoteSHA).
		SetNillableCheckedAt(p.CheckedAt).
		SetOriginSessionID(p.OriginSessionID).
		SetCreatedBy(p.CreatedBy).
		Save(ctx)
	if teament.IsConstraintError(err) {
		return fmt.Errorf("%w: %v", store.ErrCodeProjectExists, err)
	}
	if err != nil {
		return err
	}
	fillCodeProject(p, row)
	return nil
}

func (s *teamCodeProjectStore) GetProject(ctx context.Context, id string) (*store.CodeProject, error) {
	uid, err := codeProjectUUID(id)
	if err != nil {
		return nil, err
	}
	row, err := s.client.CodeProject.Get(ctx, uid)
	if teament.IsNotFound(err) {
		return nil, store.ErrCodeProjectNotFound
	}
	if err != nil {
		return nil, err
	}
	p := &store.CodeProject{}
	fillCodeProject(p, row)
	return p, nil
}

func (s *teamCodeProjectStore) ListProjects(ctx context.Context) ([]*store.CodeProject, error) {
	rows, err := s.client.CodeProject.Query().
		Order(teament.Desc(teamcodeproject.FieldUpdatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.CodeProject, 0, len(rows))
	for _, row := range rows {
		p := &store.CodeProject{}
		fillCodeProject(p, row)
		out = append(out, p)
	}
	return out, nil
}

func (s *teamCodeProjectStore) UpdateProject(ctx context.Context, p *store.CodeProject) error {
	if p == nil {
		return fmt.Errorf("code project is nil")
	}
	uid, err := codeProjectUUID(p.ID)
	if err != nil {
		return err
	}
	state, err := codePublishStateToMap(p.Publish)
	if err != nil {
		return err
	}
	setup, err := codeSetupStateToMap(p.Setup)
	if err != nil {
		return err
	}
	if err := teamcodeproject.StatusValidator(codeProjectStatus(p.Status)); err != nil {
		return err
	}
	secrets, err := codeSecretRequirementsToMaps(p.SecretRequirements)
	if err != nil {
		return err
	}
	upd := s.client.CodeProject.UpdateOneID(uid).
		SetSecretRequirements(secrets).
		SetProcessConfig(codeProcessConfigToMap(p.Process)).
		SetName(p.Name).
		SetStatus(codeProjectStatus(p.Status)).
		SetSource(codeProjectSource(p.Source)).
		SetRemoteSha(p.RemoteSHA).
		SetCurrentEnv(p.CurrentEnv).
		SetPublishState(state).
		SetSetupState(setup).
		SetResources(codeResourcesToMap(p.Resources)).
		SetOriginSessionID(p.OriginSessionID).
		SetRepoOwner(p.RepoOwner).
		SetRepoName(p.RepoName).
		SetRepoURL(p.RepoURL).
		SetCloneURL(p.CloneURL).
		SetPrivate(p.Private)
	if p.DefaultBranch != "" {
		upd = upd.SetDefaultBranch(p.DefaultBranch)
	}
	if p.CheckedAt != nil {
		upd = upd.SetCheckedAt(*p.CheckedAt)
	} else {
		upd = upd.ClearCheckedAt()
	}
	row, err := upd.Save(ctx)
	if teament.IsNotFound(err) {
		return store.ErrCodeProjectNotFound
	}
	if teament.IsConstraintError(err) {
		return fmt.Errorf("%w: %v", store.ErrCodeProjectExists, err)
	}
	if err != nil {
		return err
	}
	fillCodeProject(p, row)
	return nil
}

// SetProjectRemote writes only remote_sha and checked_at.
func (s *teamCodeProjectStore) SetProjectRemote(ctx context.Context, id, sha string, checkedAt time.Time) error {
	uid, err := codeProjectUUID(id)
	if err != nil {
		return err
	}
	err = s.client.CodeProject.UpdateOneID(uid).
		SetRemoteSha(sha).
		SetCheckedAt(checkedAt).
		Exec(ctx)
	if teament.IsNotFound(err) {
		return store.ErrCodeProjectNotFound
	}
	return err
}

// DeleteProject removes the project together with its env versions and
// session bindings.
func (s *teamCodeProjectStore) DeleteProject(ctx context.Context, id string) error {
	uid, err := codeProjectUUID(id)
	if err != nil {
		return err
	}
	tx, err := s.client.Tx(ctx)
	if err != nil {
		return err
	}
	rollback := func(err error) error {
		_ = tx.Rollback()
		return err
	}
	if err := tx.CodeProject.DeleteOneID(uid).Exec(ctx); err != nil {
		if teament.IsNotFound(err) {
			return rollback(store.ErrCodeProjectNotFound)
		}
		return rollback(err)
	}
	if _, err := tx.CodeEnvVersion.Delete().Where(teamcodeenvversion.ProjectIDEQ(uid)).Exec(ctx); err != nil {
		return rollback(err)
	}
	// Bindings that still mean something outlive the project as standalone
	// rows: the origin session, agent (role) sessions and any session with
	// a process record. Only plain project bindings (whose sessions were
	// deleted before the project) go.
	keep := teamcodesessionbinding.Or(
		teamcodesessionbinding.RoleIn(teamcodesessionbinding.RoleOrigin, teamcodesessionbinding.RoleAgent),
		teamcodesessionbinding.ProcessNotNil(),
	)
	if _, err := tx.CodeSessionBinding.Update().
		Where(teamcodesessionbinding.ProjectIDEQ(uid), keep).
		SetProjectID(uuid.Nil).
		SetEnvVersion(0).
		Save(ctx); err != nil {
		return rollback(err)
	}
	if _, err := tx.CodeSessionBinding.Delete().Where(teamcodesessionbinding.ProjectIDEQ(uid)).Exec(ctx); err != nil {
		return rollback(err)
	}
	return tx.Commit()
}

func codeEnvStatus(s store.CodeEnvStatus) teamcodeenvversion.Status {
	if s == "" {
		return teamcodeenvversion.StatusBuilding
	}
	return teamcodeenvversion.Status(s)
}

func fillCodeEnvVersion(v *store.CodeEnvVersion, row *teament.CodeEnvVersion) {
	v.ID = row.ID.String()
	v.ProjectID = row.ProjectID.String()
	v.Version = row.Version
	v.TemplateSlug = row.TemplateSlug
	v.LayerID = row.LayerID
	v.LayerChain = append([]string(nil), row.LayerChain...)
	v.CommitSHA = row.CommitSha
	v.EnvYAMLHash = row.EnvYamlHash
	v.SizeBytes = row.SizeBytes
	v.Status = store.CodeEnvStatus(row.Status)
	v.Reason = row.Reason
	v.ProofLog = row.ProofLog
	v.ProvenAt = row.ProvenAt
	v.CreatedAt = row.CreatedAt
}

// PutEnvVersion upserts by (project_id, version).
func (s *teamCodeProjectStore) PutEnvVersion(ctx context.Context, v *store.CodeEnvVersion) error {
	if v == nil {
		return fmt.Errorf("code env version is nil")
	}
	pid, err := codeProjectUUID(v.ProjectID)
	if err != nil {
		return err
	}
	if v.Version <= 0 {
		return fmt.Errorf("code env version must be positive, got %d", v.Version)
	}
	status := codeEnvStatus(v.Status)
	if err := teamcodeenvversion.StatusValidator(status); err != nil {
		return err
	}
	chain := v.LayerChain
	if chain == nil {
		chain = []string{}
	}
	existing, err := s.client.CodeEnvVersion.Query().
		Where(teamcodeenvversion.ProjectIDEQ(pid), teamcodeenvversion.VersionEQ(v.Version)).
		Only(ctx)
	if err != nil && !teament.IsNotFound(err) {
		return err
	}
	var row *teament.CodeEnvVersion
	if existing != nil {
		upd := existing.Update().
			SetTemplateSlug(v.TemplateSlug).
			SetLayerID(v.LayerID).
			SetLayerChain(chain).
			SetCommitSha(v.CommitSHA).
			SetEnvYamlHash(v.EnvYAMLHash).
			SetSizeBytes(v.SizeBytes).
			SetStatus(status).
			SetReason(v.Reason).
			SetProofLog(v.ProofLog)
		if v.ProvenAt != nil {
			upd = upd.SetProvenAt(*v.ProvenAt)
		} else {
			upd = upd.ClearProvenAt()
		}
		row, err = upd.Save(ctx)
	} else {
		create := s.client.CodeEnvVersion.Create().
			SetProjectID(pid).
			SetVersion(v.Version).
			SetTemplateSlug(v.TemplateSlug).
			SetLayerID(v.LayerID).
			SetLayerChain(chain).
			SetCommitSha(v.CommitSHA).
			SetEnvYamlHash(v.EnvYAMLHash).
			SetSizeBytes(v.SizeBytes).
			SetStatus(status).
			SetReason(v.Reason).
			SetProofLog(v.ProofLog).
			SetNillableProvenAt(v.ProvenAt)
		if strings.TrimSpace(v.ID) != "" {
			id, perr := uuid.Parse(strings.TrimSpace(v.ID))
			if perr != nil {
				return fmt.Errorf("invalid env version id %q: %w", v.ID, perr)
			}
			create = create.SetID(id)
		}
		row, err = create.Save(ctx)
	}
	if err != nil {
		return err
	}
	fillCodeEnvVersion(v, row)
	return nil
}

func (s *teamCodeProjectStore) GetEnvVersion(ctx context.Context, projectID string, version int) (*store.CodeEnvVersion, error) {
	pid, err := codeProjectUUID(projectID)
	if err != nil {
		return nil, err
	}
	row, err := s.client.CodeEnvVersion.Query().
		Where(teamcodeenvversion.ProjectIDEQ(pid), teamcodeenvversion.VersionEQ(version)).
		Only(ctx)
	if teament.IsNotFound(err) {
		return nil, store.ErrCodeEnvVersionNotFound
	}
	if err != nil {
		return nil, err
	}
	v := &store.CodeEnvVersion{}
	fillCodeEnvVersion(v, row)
	return v, nil
}

func (s *teamCodeProjectStore) ListEnvVersions(ctx context.Context, projectID string) ([]*store.CodeEnvVersion, error) {
	pid, err := codeProjectUUID(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := s.client.CodeEnvVersion.Query().
		Where(teamcodeenvversion.ProjectIDEQ(pid)).
		Order(teament.Asc(teamcodeenvversion.FieldVersion)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.CodeEnvVersion, 0, len(rows))
	for _, row := range rows {
		v := &store.CodeEnvVersion{}
		fillCodeEnvVersion(v, row)
		out = append(out, v)
	}
	return out, nil
}

// DeleteEnvVersion removes the (project, version) row.
func (s *teamCodeProjectStore) DeleteEnvVersion(ctx context.Context, projectID string, version int) error {
	pid, err := codeProjectUUID(projectID)
	if err != nil {
		return err
	}
	n, err := s.client.CodeEnvVersion.Delete().
		Where(teamcodeenvversion.ProjectIDEQ(pid), teamcodeenvversion.VersionEQ(version)).
		Exec(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrCodeEnvVersionNotFound
	}
	return nil
}

func fillCodeSessionBinding(b *store.CodeSessionBinding, row *teament.CodeSessionBinding) {
	b.SessionID = row.ID
	b.ProjectID = row.ProjectID.String()
	if row.ProjectID == uuid.Nil {
		// Standalone binding: holds a process record, no project.
		b.ProjectID = ""
	}
	b.EnvVersion = row.EnvVersion
	b.Role = store.CodeSessionRole(row.Role)
	b.UserID = row.UserID
	b.ParentSessionID = row.ParentSessionID
	b.Branch = row.Branch
	b.CreatedAt = row.CreatedAt
}

// BindSession creates or replaces the binding for b.SessionID.
func (s *teamCodeProjectStore) BindSession(ctx context.Context, b *store.CodeSessionBinding) error {
	if b == nil {
		return fmt.Errorf("code session binding is nil")
	}
	if strings.TrimSpace(b.SessionID) == "" {
		return fmt.Errorf("code session binding requires a session id")
	}
	pid, err := codeProjectUUID(b.ProjectID)
	if err != nil {
		return err
	}
	role := teamcodesessionbinding.Role(b.Role)
	if b.Role == "" {
		role = teamcodesessionbinding.RoleProject
	}
	if err := teamcodesessionbinding.RoleValidator(role); err != nil {
		return err
	}
	var row *teament.CodeSessionBinding
	existing, err := s.client.CodeSessionBinding.Get(ctx, b.SessionID)
	switch {
	case err == nil:
		branch := b.Branch
		if branch == "" && existing.ProjectID == pid {
			// A rebind to the same project without a branch (setup steps,
			// bot bridges) keeps the branch the session was created on.
			branch = existing.Branch
		}
		row, err = existing.Update().
			SetProjectID(pid).
			SetEnvVersion(b.EnvVersion).
			SetRole(role).
			SetUserID(b.UserID).
			SetBranch(branch).
			Save(ctx)
	case teament.IsNotFound(err):
		row, err = s.client.CodeSessionBinding.Create().
			SetID(b.SessionID).
			SetProjectID(pid).
			SetEnvVersion(b.EnvVersion).
			SetRole(role).
			SetUserID(b.UserID).
			SetBranch(b.Branch).
			Save(ctx)
	}
	if err != nil {
		return err
	}
	fillCodeSessionBinding(b, row)
	return nil
}

func (s *teamCodeProjectStore) GetBinding(ctx context.Context, sessionID string) (*store.CodeSessionBinding, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	row, err := s.client.CodeSessionBinding.Get(ctx, sessionID)
	if teament.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b := &store.CodeSessionBinding{}
	fillCodeSessionBinding(b, row)
	return b, nil
}

func (s *teamCodeProjectStore) ListBindings(ctx context.Context, projectID string) ([]*store.CodeSessionBinding, error) {
	pid, err := codeProjectUUID(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := s.client.CodeSessionBinding.Query().
		Where(teamcodesessionbinding.ProjectIDEQ(pid), teamcodesessionbinding.RoleNEQ(teamcodesessionbinding.RoleAgent)).
		Order(teament.Asc(teamcodesessionbinding.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.CodeSessionBinding, 0, len(rows))
	for _, row := range rows {
		b := &store.CodeSessionBinding{}
		fillCodeSessionBinding(b, row)
		out = append(out, b)
	}
	return out, nil
}

// UnbindSession removes the binding; unbinding an unbound session is a no-op.
func (s *teamCodeProjectStore) UnbindSession(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	_, err := s.client.CodeSessionBinding.Delete().
		Where(teamcodesessionbinding.IDEQ(sessionID)).
		Exec(ctx)
	return err
}

// UnbindSessionTree removes a session's binding and the bindings of its
// agent (role) sessions in one statement.
func (s *teamCodeProjectStore) UnbindSessionTree(ctx context.Context, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	_, err := s.client.CodeSessionBinding.Delete().
		Where(teamcodesessionbinding.Or(
			teamcodesessionbinding.IDEQ(sessionID),
			teamcodesessionbinding.ParentSessionIDEQ(sessionID),
		)).
		Exec(ctx)
	return err
}

// BindRoleSession binds a hidden agent session to its parent session.
func (s *teamCodeProjectStore) BindRoleSession(ctx context.Context, roleSessionID, parentSessionID, userID string) error {
	if strings.TrimSpace(roleSessionID) == "" || strings.TrimSpace(parentSessionID) == "" {
		return fmt.Errorf("role session binding requires session ids")
	}
	if roleSessionID == parentSessionID {
		return fmt.Errorf("a session cannot be its own parent")
	}
	parent, err := s.client.CodeSessionBinding.Get(ctx, parentSessionID)
	if teament.IsNotFound(err) {
		return fmt.Errorf("parent session %s is not bound", parentSessionID)
	}
	if err != nil {
		return err
	}
	if parent.Role == teamcodesessionbinding.RoleAgent {
		return fmt.Errorf("parent session %s is itself an agent session", parentSessionID)
	}
	existing, err := s.client.CodeSessionBinding.Get(ctx, roleSessionID)
	switch {
	case err == nil:
		if existing.Role != teamcodesessionbinding.RoleAgent || existing.ParentSessionID != parentSessionID {
			return fmt.Errorf("session %s is already bound", roleSessionID)
		}
		return existing.Update().SetProjectID(parent.ProjectID).SetEnvVersion(parent.EnvVersion).Exec(ctx)
	case !teament.IsNotFound(err):
		return err
	}
	err = s.client.CodeSessionBinding.Create().
		SetID(roleSessionID).
		SetProjectID(parent.ProjectID).
		SetEnvVersion(parent.EnvVersion).
		SetRole(teamcodesessionbinding.RoleAgent).
		SetUserID(userID).
		SetParentSessionID(parentSessionID).
		Exec(ctx)
	if teament.IsConstraintError(err) {
		return nil
	}
	return err
}

// ListRoleSessions returns the agent bindings of a parent session.
func (s *teamCodeProjectStore) ListRoleSessions(ctx context.Context, parentID string) ([]*store.CodeSessionBinding, error) {
	if strings.TrimSpace(parentID) == "" {
		return nil, nil
	}
	rows, err := s.client.CodeSessionBinding.Query().
		Where(teamcodesessionbinding.ParentSessionIDEQ(parentID), teamcodesessionbinding.RoleEQ(teamcodesessionbinding.RoleAgent)).
		Order(teament.Asc(teamcodesessionbinding.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.CodeSessionBinding, 0, len(rows))
	for _, row := range rows {
		b := &store.CodeSessionBinding{}
		fillCodeSessionBinding(b, row)
		out = append(out, b)
	}
	return out, nil
}

// EnsureStandaloneBinding creates a project-less binding when none exists.
func (s *teamCodeProjectStore) EnsureStandaloneBinding(ctx context.Context, sessionID, userID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return fmt.Errorf("code session binding requires a session id")
	}
	if _, err := s.client.CodeSessionBinding.Get(ctx, sessionID); err == nil {
		return nil
	} else if !teament.IsNotFound(err) {
		return err
	}
	err := s.client.CodeSessionBinding.Create().
		SetID(sessionID).
		SetProjectID(uuid.Nil).
		SetRole(teamcodesessionbinding.RoleProject).
		SetUserID(userID).
		Exec(ctx)
	if teament.IsConstraintError(err) {
		return nil // created concurrently
	}
	return err
}

// codeProcessDoc is the JSON shape of the process column.
type codeProcessDoc struct {
	Run     json.RawMessage   `json:"run,omitempty"`
	History []json.RawMessage `json:"history,omitempty"`
	Feature string            `json:"feature,omitempty"`
}

// GetProcess returns the process record of a bound session.
func (s *teamCodeProjectStore) GetProcess(ctx context.Context, sessionID string) (*store.CodeProcessRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	row, err := s.client.CodeSessionBinding.Get(ctx, sessionID)
	if teament.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec := &store.CodeProcessRecord{
		Rev:        row.ProcessRev,
		LeaseOwner: row.ProcessLeaseOwner,
		LeaseUntil: row.ProcessLeaseUntil,
	}
	if len(row.Process) > 0 {
		raw, err := json.Marshal(row.Process)
		if err != nil {
			return nil, fmt.Errorf("marshal process: %w", err)
		}
		var doc codeProcessDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("decode process: %w", err)
		}
		rec.Run, rec.History, rec.Feature = doc.Run, doc.History, doc.Feature
	}
	return rec, nil
}

// CASProcess writes the record when process_rev still equals expectRev.
func (s *teamCodeProjectStore) CASProcess(ctx context.Context, sessionID string, expectRev int64, rec store.CodeProcessRecord) (int64, error) {
	raw, err := json.Marshal(codeProcessDoc{Run: rec.Run, History: rec.History, Feature: rec.Feature})
	if err != nil {
		return 0, fmt.Errorf("marshal process: %w", err)
	}
	doc := map[string]any{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return 0, fmt.Errorf("encode process: %w", err)
	}
	n, err := s.client.CodeSessionBinding.Update().
		Where(teamcodesessionbinding.IDEQ(sessionID), teamcodesessionbinding.ProcessRevEQ(expectRev)).
		SetProcess(doc).
		SetProcessRev(expectRev + 1).
		Save(ctx)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, store.ErrCodeProcessConflict
	}
	return expectRev + 1, nil
}

// AcquireProcessLease takes the lease when free, expired or already owned.
func (s *teamCodeProjectStore) AcquireProcessLease(ctx context.Context, sessionID, owner string, until time.Time) error {
	if owner == "" {
		return fmt.Errorf("code process lease requires an owner")
	}
	now := time.Now()
	n, err := s.client.CodeSessionBinding.Update().
		Where(
			teamcodesessionbinding.IDEQ(sessionID),
			teamcodesessionbinding.Or(
				teamcodesessionbinding.ProcessLeaseOwnerEQ(""),
				teamcodesessionbinding.ProcessLeaseOwnerEQ(owner),
				teamcodesessionbinding.ProcessLeaseUntilIsNil(),
				teamcodesessionbinding.ProcessLeaseUntilLT(now),
			),
		).
		SetProcessLeaseOwner(owner).
		SetProcessLeaseUntil(until).
		Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		if _, gerr := s.client.CodeSessionBinding.Get(ctx, sessionID); teament.IsNotFound(gerr) {
			return store.ErrCodeProjectNotFound
		}
		return store.ErrCodeProcessLeased
	}
	return nil
}

// ReleaseProcessLease clears the lease held by owner.
func (s *teamCodeProjectStore) ReleaseProcessLease(ctx context.Context, sessionID, owner string) error {
	_, err := s.client.CodeSessionBinding.Update().
		Where(teamcodesessionbinding.IDEQ(sessionID), teamcodesessionbinding.ProcessLeaseOwnerEQ(owner)).
		SetProcessLeaseOwner("").
		ClearProcessLeaseUntil().
		Save(ctx)
	return err
}

// ListRecoverableProcesses lists bindings whose current run is running and
// whose process lease is free or expired (the recovery sweep's candidates).
func (s *teamCodeProjectStore) ListRecoverableProcesses(ctx context.Context, now time.Time, limit int) ([]*store.CodeSessionBinding, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.client.CodeSessionBinding.Query().
		Where(
			teamcodesessionbinding.ProcessNotNil(),
			teamcodesessionbinding.RoleNEQ(teamcodesessionbinding.RoleAgent),
			teamcodesessionbinding.Or(
				teamcodesessionbinding.ProcessLeaseOwnerEQ(""),
				teamcodesessionbinding.ProcessLeaseUntilIsNil(),
				teamcodesessionbinding.ProcessLeaseUntilLT(now),
			),
			// Only runs that are still running need recovery. Finished,
			// paused and waiting runs (whose leases were released) would
			// otherwise fill every batch.
			func(sel *entsql.Selector) {
				sel.Where(sqljson.ValueEQ(sel.C(teamcodesessionbinding.FieldProcess), "running", sqljson.DotPath("run.status")))
			},
		).
		Order(teament.Asc(teamcodesessionbinding.FieldProcessLeaseUntil)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.CodeSessionBinding, 0, len(rows))
	for _, row := range rows {
		b := &store.CodeSessionBinding{}
		fillCodeSessionBinding(b, row)
		out = append(out, b)
	}
	return out, nil
}
