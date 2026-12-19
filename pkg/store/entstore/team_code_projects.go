package entstore

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	teament "github.com/SAP/astonish/ent/team"
	teamcodeenvversion "github.com/SAP/astonish/ent/team/codeenvversion"
	teamcodeproject "github.com/SAP/astonish/ent/team/codeproject"
	teamcoderecipe "github.com/SAP/astonish/ent/team/codereciperevision"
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
	p.Publish = codePublishStateFromMap(row.PublishState)
	p.Setup = codeSetupStateFromMap(row.SetupState)
	p.Resources = codeResourcesFromMap(row.Resources)
	p.RecipeRevision = row.RecipeRevision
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
		SetRecipeRevision(p.RecipeRevision).
		SetSecretRequirements(secrets).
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
		SetRecipeRevision(p.RecipeRevision).
		SetSecretRequirements(secrets).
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
	if _, err := tx.CodeSessionBinding.Delete().Where(teamcodesessionbinding.ProjectIDEQ(uid)).Exec(ctx); err != nil {
		return rollback(err)
	}
	if _, err := tx.CodeRecipeRevision.Delete().Where(teamcoderecipe.ProjectIDEQ(uid)).Exec(ctx); err != nil {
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
	v.LockHash = row.LockHash
	v.RecipeRevision = row.RecipeRevision
	v.TestBaseline = row.TestBaseline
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
			SetLockHash(v.LockHash).
			SetRecipeRevision(v.RecipeRevision).
			SetTestBaseline(v.TestBaseline).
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
			SetLockHash(v.LockHash).
			SetRecipeRevision(v.RecipeRevision).
			SetTestBaseline(v.TestBaseline).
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
	b.EnvVersion = row.EnvVersion
	b.Role = store.CodeSessionRole(row.Role)
	b.UserID = row.UserID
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
		row, err = existing.Update().
			SetProjectID(pid).
			SetEnvVersion(b.EnvVersion).
			SetRole(role).
			SetUserID(b.UserID).
			Save(ctx)
	case teament.IsNotFound(err):
		row, err = s.client.CodeSessionBinding.Create().
			SetID(b.SessionID).
			SetProjectID(pid).
			SetEnvVersion(b.EnvVersion).
			SetRole(role).
			SetUserID(b.UserID).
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
		Where(teamcodesessionbinding.ProjectIDEQ(pid)).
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

func fillCodeRecipeRevision(r *store.CodeRecipeRevision, row *teament.CodeRecipeRevision) {
	r.ID = row.ID.String()
	r.ProjectID = row.ProjectID.String()
	r.Revision = row.Revision
	r.RecipeYAML = row.RecipeYaml
	r.StartScript = row.StartScript
	r.Source = store.CodeRecipeSource(row.Source)
	r.SessionID = row.SessionID
	r.Author = row.Author
	r.Note = row.Note
	r.CreatedAt = row.CreatedAt
}

// PutRecipeRevision inserts a recipe revision.
func (s *teamCodeProjectStore) PutRecipeRevision(ctx context.Context, r *store.CodeRecipeRevision) error {
	if r == nil {
		return fmt.Errorf("code recipe revision is nil")
	}
	pid, err := codeProjectUUID(r.ProjectID)
	if err != nil {
		return err
	}
	if r.Revision <= 0 {
		return fmt.Errorf("code recipe revision must be positive, got %d", r.Revision)
	}
	src := teamcoderecipe.Source(r.Source)
	if r.Source == "" {
		src = teamcoderecipe.SourceSettings
	}
	if err := teamcoderecipe.SourceValidator(src); err != nil {
		return err
	}
	row, err := s.client.CodeRecipeRevision.Create().
		SetProjectID(pid).
		SetRevision(r.Revision).
		SetRecipeYaml(r.RecipeYAML).
		SetStartScript(r.StartScript).
		SetSource(src).
		SetSessionID(r.SessionID).
		SetAuthor(r.Author).
		SetNote(r.Note).
		Save(ctx)
	if teament.IsConstraintError(err) {
		return fmt.Errorf("%w: %v", store.ErrCodeProjectExists, err)
	}
	if err != nil {
		return err
	}
	fillCodeRecipeRevision(r, row)
	return nil
}

func (s *teamCodeProjectStore) GetRecipeRevision(ctx context.Context, projectID string, revision int) (*store.CodeRecipeRevision, error) {
	pid, err := codeProjectUUID(projectID)
	if err != nil {
		return nil, err
	}
	row, err := s.client.CodeRecipeRevision.Query().
		Where(teamcoderecipe.ProjectIDEQ(pid), teamcoderecipe.RevisionEQ(revision)).
		Only(ctx)
	if teament.IsNotFound(err) {
		return nil, store.ErrCodeRecipeRevisionNotFound
	}
	if err != nil {
		return nil, err
	}
	r := &store.CodeRecipeRevision{}
	fillCodeRecipeRevision(r, row)
	return r, nil
}

func (s *teamCodeProjectStore) ListRecipeRevisions(ctx context.Context, projectID string) ([]*store.CodeRecipeRevision, error) {
	pid, err := codeProjectUUID(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := s.client.CodeRecipeRevision.Query().
		Where(teamcoderecipe.ProjectIDEQ(pid)).
		Order(teament.Desc(teamcoderecipe.FieldRevision)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]*store.CodeRecipeRevision, 0, len(rows))
	for _, row := range rows {
		r := &store.CodeRecipeRevision{}
		fillCodeRecipeRevision(r, row)
		out = append(out, r)
	}
	return out, nil
}
