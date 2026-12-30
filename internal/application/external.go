package application

import (
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
	"releasecontrol/internal/workerconfig"
	"releasecontrol/internal/workspace"
)

var repositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
var gitlabRepositoryName = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)
var imageName = regexp.MustCompile(`^ghcr\.io/[a-z0-9][a-z0-9._/-]+$`)

func connection(st *domain.State, i string) *domain.GitHubConnection {
	for n := range st.GitHubConnections {
		if st.GitHubConnections[n].ID == i {
			return &st.GitHubConnections[n]
		}
	}
	return nil
}
func repositoryBinding(st *domain.State, i string) *domain.RepositoryBinding {
	if !repositoryAttached(st, i) {
		return nil
	}
	for n := len(st.RepositoryBindings) - 1; n >= 0; n-- {
		if st.RepositoryBindings[n].RepositoryID == i {
			return &st.RepositoryBindings[n]
		}
	}
	return nil
}

func validRepositoryNote(note string) bool {
	return utf8.ValidString(note) && utf8.RuneCountInString(note) <= 500
}

func detachRepository(st *domain.State, c domain.Command, at time.Time, repository *domain.Repository) error {
	if repository.DetachedAt != nil {
		return nil
	}
	components, mappings, integrations, operations, jobs := []string{}, []string{}, []string{}, []string{}, []string{}
	for _, app := range st.Applications {
		if app.RepositoryID == repository.ID {
			components = append(components, app.ID)
		}
	}
	for _, binding := range st.EnvironmentBindings {
		if binding.RepositoryID == repository.ID {
			mappings = append(mappings, binding.ID)
		}
	}
	for _, in := range st.Integrations {
		if in.Status == "released" {
			continue
		}
		if slices.Contains(integrationRepositoryReferences(in), repository.ID) {
			integrations = append(integrations, in.ID)
		}
	}
	for _, op := range st.Operations {
		if terminalOperation(op.Status) {
			continue
		}
		if operationUsesRepository(op, repository.ID) {
			operations = append(operations, op.ID)
		}
	}
	for _, job := range st.WorkerJobs {
		usesRepository := job.Inputs.RepositoryID == repository.ID
		if job.Inputs.Registry != nil {
			usesRepository = usesRepository || job.Inputs.Registry.Scope.RepositoryID == repository.ID
		}
		if !terminalWorkerJob(job.Status) && usesRepository {
			jobs = append(jobs, job.ID)
		}
	}
	for _, ids := range [][]string{components, mappings, integrations, operations, jobs} {
		slices.Sort(ids)
	}
	reasons := []string{}
	for _, group := range []struct {
		name string
		ids  []string
	}{{"components", components}, {"environment mappings", mappings}, {"unfinished integrations", integrations}, {"unfinished operations", operations}, {"unfinished worker jobs", jobs}} {
		if len(group.ids) > 0 {
			reasons = append(reasons, group.name+" ["+strings.Join(group.ids, ", ")+"]")
		}
	}
	if len(reasons) > 0 {
		return invalid("repository cannot be detached: %s", strings.Join(reasons, "; "))
	}
	repository.DetachedAt = &at
	if registered := registeredRepositoryByID(st, historyRepositoryID(st, repository.ID)); registered != nil && registered.DefaultProductID == c.ProductID {
		registered.DefaultProductID = ""
	}
	return nil
}

func operationUsesRepository(op domain.ExternalOperation, repositoryID string) bool {
	if op.RepositoryID == repositoryID {
		return true
	}
	for _, source := range op.Sources {
		if source.RepositoryID == repositoryID {
			return true
		}
	}
	if op.MainCandidate != nil {
		for _, source := range op.MainCandidate.Sources {
			if source.RepositoryID == repositoryID {
				return true
			}
		}
	}
	if op.Snapshot != nil && (op.Snapshot.Source.RepositoryID == repositoryID || op.Snapshot.GitOps.RepositoryID == repositoryID || op.Snapshot.Application.RepositoryID == repositoryID) {
		return true
	}
	for _, deployment := range op.PreparedDeployments {
		if deployment.Source.RepositoryID == repositoryID || deployment.GitOps.RepositoryID == repositoryID || deployment.Application.RepositoryID == repositoryID {
			return true
		}
	}
	if op.CompositionSnapshot != nil {
		for _, app := range op.CompositionSnapshot.ApplicationSnapshots {
			if app.RepositoryID == repositoryID {
				return true
			}
		}
		for _, revision := range op.CompositionSnapshot.RevisionSnapshots {
			if revision.RepositoryID == repositoryID {
				return true
			}
		}
	}
	return false
}

func terminalWorkerJob(status string) bool {
	return status == "SUCCEEDED" || status == "FAILED" || status == "CANCELLED" || status == "DEADLINE_EXCEEDED"
}
func repositoryByID(st *domain.State, id string) *domain.Repository {
	for i := range st.Repositories {
		if st.Repositories[i].ID == id {
			return &st.Repositories[i]
		}
	}
	return nil
}
func repositoryLocator(st *domain.State, b domain.RepositoryBinding) string {
	for _, repo := range st.Repositories {
		if repo.ID != b.RepositoryID {
			continue
		}
		for _, registered := range st.RegisteredRepositories {
			if registered.ID == repo.RegisteredRepositoryID && registered.ProviderRepositoryID > 0 {
				return strconv.FormatInt(registered.ProviderRepositoryID, 10)
			}
		}
	}
	return b.FullName
}
func configuredBase(binding domain.RepositoryBinding) string {
	if binding.BaseBranch != "" {
		return binding.BaseBranch
	}
	return binding.DefaultBranch
}
func componentBuild(st *domain.State, i string) *domain.ComponentBuild {
	for n := len(st.ComponentBuilds) - 1; n >= 0; n-- {
		if st.ComponentBuilds[n].ApplicationID == i {
			return &st.ComponentBuilds[n]
		}
	}
	return nil
}
func environmentBinding(st *domain.State, env, app string) *domain.EnvironmentBinding {
	for n := len(st.EnvironmentBindings) - 1; n >= 0; n-- {
		v := &st.EnvironmentBindings[n]
		if v.EnvironmentID == env && v.ApplicationID == app {
			return v
		}
	}
	return nil
}
func scopedConnection(st *domain.State, id, product string) (*domain.GitHubConnection, error) {
	c := connection(st, id)
	if c == nil || product == "" {
		return nil, invalid("product connection grant required")
	}
	if c.ProductID == product {
		return c, nil
	}
	for _, g := range st.ConnectionGrants {
		if g.ConnectionID == id && g.ProductID == product {
			return c, nil
		}
	}
	return nil, invalid("product has no grant for instance connection")
}
func registeredRepository(st *domain.State, connectionID, fullName string) *domain.RegisteredRepository {
	return registeredRepositoryIdentity(st, connectionID, fullName, 0)
}
func registeredRepositoryIdentity(st *domain.State, connectionID, fullName string, providerID int64) *domain.RegisteredRepository {
	conn := connection(st, connectionID)
	if conn == nil {
		return nil
	}
	api := strings.TrimRight(conn.Config.APIURL, "/")
	for i := range st.RegisteredRepositories {
		v := &st.RegisteredRepositories[i]
		vAPI := v.ProviderAPIURL
		if vAPI == "" {
			if original := connection(st, v.ConnectionID); original != nil {
				vAPI = strings.TrimRight(original.Config.APIURL, "/")
			}
		}
		if vAPI != api {
			continue
		}
		if providerID > 0 && v.ProviderRepositoryID > 0 {
			if v.ProviderRepositoryID != providerID {
				continue
			}
		} else if !strings.EqualFold(v.FullName, fullName) {
			continue
		}
		return v
	}
	return nil
}
func associateRegistryConnection(v *domain.RegisteredRepository, conn *domain.GitHubConnection) {
	v.ProviderAPIURL = strings.TrimRight(conn.Config.APIURL, "/")
	if !slices.Contains(v.ConnectionIDs, conn.ID) {
		v.ConnectionIDs = append(v.ConnectionIDs, conn.ID)
	}
}

func secretRef(ref string) bool {
	return (strings.HasPrefix(ref, "env:") && len(ref) > 4 && !strings.ContainsAny(ref[4:], " /\n\r\t")) || (strings.HasPrefix(ref, "file:/") && len(ref) > 6 && !strings.ContainsAny(ref, "\n\r"))
}
func terminalOperation(status string) bool {
	return domain.TerminalOperation(status)
}
func pendingRefresh(st *domain.State, kind, productID, integrationID, repositoryID, environmentID, applicationID string) *domain.ExternalOperation {
	for i := range st.Operations {
		op := &st.Operations[i]
		if op.Kind == kind && op.ProductID == productID && op.IntegrationID == integrationID && op.RepositoryID == repositoryID && op.EnvironmentID == environmentID && op.ApplicationID == applicationID && !terminalOperation(op.Status) {
			return op
		}
	}
	return nil
}
func applyExternal(st *domain.State, c domain.Command, m domain.Meta, authority *workerconfig.Authority) (any, domain.Meta, error) {
	s := &Service{externalWorkers: authority}
	switch c.Action {
	case "detach_repository":
		if len(c.Data) != 0 {
			return nil, m, invalid("detach_repository does not accept data")
		}
		repository := repositoryByID(st, c.ID)
		if repository == nil || repository.ProductID != c.ProductID {
			return nil, m, missing("repository", c.ID)
		}
		if err := detachRepository(st, c, m.CreatedAt, repository); err != nil {
			return nil, m, err
		}
		return *repository, m, nil
	case "refresh_environment_runtime":
		var input struct {
			EnvironmentID string `json:"environment_id"`
			ApplicationID string `json:"application_id"`
		}
		if err := decode(c.Data, &input); err != nil {
			return nil, m, err
		}
		env := environmentByID(st, input.EnvironmentID)
		if env == nil || env.ProductID != c.ProductID {
			return nil, m, invalid("environment must belong to product")
		}
		if input.ApplicationID != "" {
			a := applicationByID(st, input.ApplicationID)
			if a == nil || a.ProductID != c.ProductID {
				return nil, m, invalid("component must belong to product")
			}
		}
		if existing := pendingRefresh(st, "REFRESH_RUNTIME", c.ProductID, "", "", input.EnvironmentID, input.ApplicationID); existing != nil {
			return *existing, existing.Meta, nil
		}
		v := domain.ExternalOperation{Meta: m, Kind: "REFRESH_RUNTIME", EnvironmentID: input.EnvironmentID, ApplicationID: input.ApplicationID, Status: "PENDING", RequestedBy: c.Actor, Phase: "OBSERVE_RUNTIME", CurrentStep: "OBSERVE_RUNTIME", NextAttemptAt: m.CreatedAt}
		st.Operations = append(st.Operations, v)
		return v, m, nil

	case "grant_connection":
		var input struct {
			ConnectionID string `json:"connection_id"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		if !productExists(st, c.ProductID) || connection(st, input.ConnectionID) == nil {
			return nil, m, invalid("existing product and instance connection required")
		}
		for _, g := range st.ConnectionGrants {
			if g.ProductID == c.ProductID && g.ConnectionID == input.ConnectionID {
				return nil, m, invalid("connection grant already exists")
			}
		}
		v := domain.ConnectionGrant{Meta: m, ConnectionID: input.ConnectionID}
		st.ConnectionGrants = append(st.ConnectionGrants, v)
		return v, m, nil
	case "watch_jenkins_job":
		var input struct {
			ConnectionID   string `json:"connection_id"`
			JobPath        string `json:"job_path"`
			RepositoryID   string `json:"repository_id"`
			ImageParameter string `json:"image_parameter"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		conn, e := scopedConnection(st, input.ConnectionID, c.ProductID)
		if e != nil {
			return nil, m, e
		}
		if conn.Config.ProviderKind != "jenkins" {
			return nil, m, invalid("Jenkins connection required")
		}
		if _, e = jenkinsprovider.ValidateJobPath(input.JobPath); e != nil {
			return nil, m, invalid("valid Jenkins job_path required")
		}
		if input.RepositoryID != "" {
			r := repositoryByID(st, input.RepositoryID)
			if r == nil || r.ProductID != c.ProductID || !repositoryAttached(st, r.ID) {
				return nil, m, invalid("repository must belong to product")
			}
		}
		for _, j := range st.JenkinsJobs {
			if j.ProductID == c.ProductID && j.ConnectionID == input.ConnectionID && j.JobPath == input.JobPath {
				return nil, m, invalid("Jenkins job already watched")
			}
		}
		if len(st.JenkinsJobs) >= maxJenkinsJobs {
			return nil, m, invalid("at most 50 Jenkins jobs can be watched per instance")
		}
		v := domain.JenkinsJob{Meta: m, ConnectionID: input.ConnectionID, JobPath: input.JobPath, RepositoryID: input.RepositoryID, ImageParameter: strings.TrimSpace(input.ImageParameter)}
		st.JenkinsJobs = append(st.JenkinsJobs, v)
		return v, m, nil
	case "unwatch_jenkins_job":
		var input struct {
			JobID string `json:"job_id"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		found := false
		jobs := st.JenkinsJobs[:0]
		removed := map[string]bool{}
		for _, j := range st.JenkinsJobs {
			if j.ID == input.JobID && j.ProductID == c.ProductID {
				found = true
				removed[j.ID] = true
			} else {
				jobs = append(jobs, j)
			}
		}
		if !found {
			return nil, m, missing("Jenkins job", input.JobID)
		}
		st.JenkinsJobs = jobs
		rows := st.JenkinsBuildObservations[:0]
		for _, row := range st.JenkinsBuildObservations {
			if !removed[row.JobID] {
				rows = append(rows, row)
			}
		}
		st.JenkinsBuildObservations = rows
		return map[string]string{"removed_job_id": input.JobID}, m, nil
	case "create_github_connection":
		var input struct {
			Name                  string `json:"name"`
			AppID                 int64  `json:"app_id"`
			InstallationID        int64  `json:"installation_id"`
			PrivateKeyRef         string `json:"private_key_ref"`
			Owner                 string `json:"owner"`
			APIURL                string `json:"api_url"`
			RegistryCredentialRef string `json:"registry_credential_ref"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		if c.ProductID != "" && !productExists(st, c.ProductID) {
			return nil, m, missing("product", c.ProductID)
		}
		if strings.TrimSpace(input.Name) == "" || input.AppID <= 0 || input.InstallationID <= 0 || input.Owner == "" || !secretRef(input.PrivateKeyRef) {
			return nil, m, invalid("name, app_id, installation_id, owner and env:/file: private_key_ref required")
		}
		if input.APIURL == "" {
			input.APIURL = "https://api.github.com"
		}
		u, e := url.Parse(input.APIURL)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, m, invalid("api_url must be an HTTPS API origin/base")
		}
		if input.RegistryCredentialRef != "" {
			return nil, m, invalid("permanent registry credentials are not supported; use the correlated Actions report")
		}
		v := domain.GitHubConnection{Meta: m, Name: input.Name, Config: delivery.Connection{ID: m.ID, AppID: input.AppID, InstallationID: input.InstallationID, PrivateKeyRef: input.PrivateKeyRef, Owner: input.Owner, APIURL: strings.TrimRight(input.APIURL, "/")}}
		v.ProductID = ""
		if c.ProductID != "" {
			gm := m
			gm.ID = id()
			st.ConnectionGrants = append(st.ConnectionGrants, domain.ConnectionGrant{Meta: gm, ConnectionID: v.ID})
		}
		st.GitHubConnections = append(st.GitHubConnections, v)
		return v, m, nil
	case "create_gitlab_connection":
		var input struct {
			Name     string `json:"name"`
			BaseURL  string `json:"base_url"`
			TokenRef string `json:"token_ref"`
			CARef    string `json:"ca_ref"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		if c.ProductID != "" && !productExists(st, c.ProductID) {
			return nil, m, missing("product", c.ProductID)
		}
		u, e := url.Parse(input.BaseURL)
		if strings.TrimSpace(input.Name) == "" || !strings.HasPrefix(input.TokenRef, "file:/") || !secretRef(input.TokenRef) || e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, m, invalid("name, HTTPS base_url and file:/run/secrets token_ref required")
		}
		if input.CARef != "" && !strings.HasPrefix(input.CARef, "file:/") {
			return nil, m, invalid("ca_ref must reference a PEM file under RCP_SECRET_DIR")
		}
		v := domain.GitHubConnection{Meta: m, Name: input.Name, Config: delivery.Connection{ID: m.ID, ProviderKind: "gitlab", APIURL: strings.TrimRight(input.BaseURL, "/"), TokenRef: input.TokenRef, CARef: input.CARef}}
		v.ProductID = ""
		if c.ProductID != "" {
			gm := m
			gm.ID = id()
			st.ConnectionGrants = append(st.ConnectionGrants, domain.ConnectionGrant{Meta: gm, ConnectionID: v.ID})
		}
		st.GitHubConnections = append(st.GitHubConnections, v)
		return v, m, nil
	case "create_jenkins_connection":
		var input struct {
			Name     string `json:"name"`
			BaseURL  string `json:"base_url"`
			TokenRef string `json:"token_ref"`
			CARef    string `json:"ca_ref"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		if c.ProductID != "" && !productExists(st, c.ProductID) {
			return nil, m, missing("product", c.ProductID)
		}
		u, e := url.Parse(input.BaseURL)
		if strings.TrimSpace(input.Name) == "" || !strings.HasPrefix(input.TokenRef, "file:/") || !secretRef(input.TokenRef) || e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, m, invalid("name, HTTPS base_url and file: token_ref required")
		}
		if input.CARef != "" && (!strings.HasPrefix(input.CARef, "file:/") || !secretRef(input.CARef)) {
			return nil, m, invalid("ca_ref must reference a PEM file under RCP_SECRET_DIR")
		}
		v := domain.GitHubConnection{Meta: m, Name: strings.TrimSpace(input.Name), Config: delivery.Connection{ID: m.ID, ProviderKind: "jenkins", APIURL: strings.TrimRight(input.BaseURL, "/"), TokenRef: input.TokenRef, CARef: input.CARef}}
		v.ProductID = ""
		if c.ProductID != "" {
			gm := m
			gm.ID = id()
			st.ConnectionGrants = append(st.ConnectionGrants, domain.ConnectionGrant{Meta: gm, ConnectionID: v.ID})
		}
		st.GitHubConnections = append(st.GitHubConnections, v)
		return v, m, nil
	case "import_repository":
		var input struct {
			BaseBranch    string  `json:"base_branch"`
			ConnectionID  string  `json:"connection_id"`
			FullName      string  `json:"full_name"`
			Role          string  `json:"role"`
			DefaultBranch string  `json:"default_branch"`
			URL           string  `json:"url"`
			Note          *string `json:"note"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		if input.BaseBranch == "" {
			input.BaseBranch = input.DefaultBranch
		}
		if workspace.CloneURLHasCredentials(input.URL) {
			return nil, m, invalid("repository clone URL must not contain credentials, query parameters or a fragment")
		}
		if !safeBranch(input.BaseBranch) {
			return nil, m, invalid("valid base_branch required")
		}
		conn, e := scopedConnection(st, input.ConnectionID, c.ProductID)
		if e != nil {
			return nil, m, e
		}
		validRepositoryName := repositoryName.MatchString(input.FullName)
		if conn.Config.ProviderKind == "gitlab" {
			validRepositoryName = gitlabRepositoryName.MatchString(input.FullName)
		}
		if !validRepositoryName || conn.Config.ProviderKind != "gitlab" && !strings.EqualFold(strings.Split(input.FullName, "/")[0], conn.Config.Owner) || !slices.Contains(domain.RepositoryRoles(), input.Role) || !safeBranch(input.DefaultBranch) {
			return nil, m, invalid("repository owner, valid role and default_branch required")
		}
		if input.Note != nil && !validRepositoryNote(*input.Note) {
			return nil, m, invalid("repository note must be valid text up to 500 characters")
		}
		for _, binding := range currentRepositoryBindings(st) {
			if binding.ProductID == c.ProductID && strings.EqualFold(binding.FullName, input.FullName) {
				return nil, m, invalid("repository already imported")
			}
		}
		registered := registeredRepository(st, input.ConnectionID, input.FullName)
		if registered == nil {
			rm := m
			rm.ID = id()
			rm.ProductID = ""
			st.RegisteredRepositories = append(st.RegisteredRepositories, domain.RegisteredRepository{Meta: rm, ConnectionID: input.ConnectionID, FullName: input.FullName, DefaultBranch: input.DefaultBranch, URL: input.URL})
			registered = &st.RegisteredRepositories[len(st.RegisteredRepositories)-1]
		}
		associateRegistryConnection(registered, conn)
		if registered.DefaultProductID == "" {
			attached := attachedProducts(st, registered.ID)
			if len(attached) == 1 {
				registered.DefaultProductID = attached[0]
			}
			if len(attached) == 0 {
				registered.DefaultProductID = c.ProductID
			}
		}
		providerKind := conn.Config.ProviderKind
		if providerKind == "" {
			providerKind = "github"
		}
		var repo *domain.Repository
		for i := range st.Repositories {
			candidate := &st.Repositories[i]
			if candidate.ProductID == c.ProductID && candidate.RegisteredRepositoryID == registered.ID {
				if candidate.DetachedAt == nil {
					return nil, m, invalid("repository already imported")
				}
				repo = candidate
				break
			}
		}
		if repo == nil {
			v := domain.Repository{RegisteredRepositoryID: registered.ID, Meta: m}
			st.Repositories = append(st.Repositories, v)
			repo = &st.Repositories[len(st.Repositories)-1]
		}
		repo.Role, repo.Name, repo.URL, repo.Provider = input.Role, input.FullName, input.URL, providerKind
		repo.RegisteredRepositoryID = registered.ID
		repo.DetachedAt = nil
		repo.Actor, repo.UpdatedAt = c.Actor, m.UpdatedAt
		if input.Note != nil {
			repo.Note = *input.Note
		}
		if repo.URL == "" {
			if providerKind == "gitlab" && registered.URL != "" {
				repo.URL = registered.URL
			} else if providerKind == "gitlab" {
				repo.URL = strings.TrimRight(conn.Config.APIURL, "/") + "/" + input.FullName
			} else {
				repo.URL = "https://github.com/" + input.FullName
			}
		}
		bindingMeta := m
		bindingMeta.ID = id()
		binding := domain.RepositoryBinding{BaseBranch: input.BaseBranch, Meta: bindingMeta, RepositoryID: repo.ID, ConnectionID: input.ConnectionID, FullName: input.FullName, Role: input.Role, DefaultBranch: input.DefaultBranch}
		st.RepositoryBindings = append(st.RepositoryBindings, binding)
		return *repo, m, nil
	case "set_repository_default_product":
		var repository *domain.Repository
		for i := range st.Repositories {
			if st.Repositories[i].ID == c.ID {
				repository = &st.Repositories[i]
				break
			}
		}
		if repository == nil || repository.ProductID != c.ProductID || !repositoryAttached(st, repository.ID) {
			return nil, m, missing("repository", c.ID)
		}
		registeredID := historyRepositoryID(st, repository.ID)
		registered := registeredRepositoryByID(st, registeredID)
		if registered == nil {
			return nil, m, missing("repository", c.ID)
		}
		registered.DefaultProductID = c.ProductID
		result := *repository
		result.Usual = true
		return result, m, nil
	case "configure_component":
		var input struct {
			Native          *domain.NativeBinding `json:"native"`
			Mode            string                `json:"mode"`
			Profile         string                `json:"profile"`
			RebuildMissing  bool                  `json:"rebuild_missing"`
			ApplicationID   string                `json:"application_id"`
			ConnectionID    string                `json:"connection_id"`
			Workflow        string                `json:"workflow"`
			ImageRepository string                `json:"image_repository"`
			WorkflowRef     string                `json:"workflow_ref"`
			Inputs          map[string]string     `json:"inputs"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		app := applicationByID(st, input.ApplicationID)
		if app == nil || app.ProductID != c.ProductID || domain.ComponentKind(*app) != "APPLICATION" {
			return nil, m, invalid("application must belong to product")
		}
		binding := repositoryBinding(st, app.RepositoryID)
		if binding == nil || !domain.IsSourceRole(binding.Role) || binding.ConnectionID != input.ConnectionID {
			return nil, m, invalid("component requires SOURCE repository and its connection")
		}
		if _, e := scopedConnection(st, input.ConnectionID, c.ProductID); e != nil {
			return nil, m, e
		}
		if input.Mode == "NATIVE" {
			if nativeQuarantined(st, c.ProductID) || !workerconfig.ValidIdentifier(input.Profile) || input.Workflow != "" || input.WorkflowRef != "" || len(input.Inputs) > 0 || input.RebuildMissing || input.ImageRepository == "" || strings.ContainsAny(input.ImageRepository, " @\n\r") {
				return nil, m, invalid("invalid native existing-artifact configuration or quarantine")
			}
			if input.Native != nil {
				if _, _, err := s.nativeRecipes(c.ProductID, *app, input.Profile, input.ImageRepository, input.Native); err != nil {
					return nil, m, err
				}
			}
		} else if input.Mode != "" && input.Mode != "GITHUB_ACTIONS" {
			return nil, m, invalid("unknown component build mode")
		} else if input.Workflow == "" || strings.ContainsAny(input.Workflow, "\n\r") || !imageName.MatchString(input.ImageRepository) {
			return nil, m, invalid("workflow and ghcr.io image_repository required")
		}
		if input.Mode != "NATIVE" && input.Native != nil {
			return nil, m, invalid("native binding requires native mode")
		}
		if input.WorkflowRef != "" && !safeBranch(input.WorkflowRef) {
			return nil, m, invalid("invalid workflow_ref")
		}
		for key := range input.Inputs {
			if slices.Contains([]string{"source_sha", "image_tag", "operation_id", "image_repository"}, key) {
				return nil, m, invalid("reserved workflow input %s", key)
			}
		}
		v := domain.ComponentBuild{Native: input.Native, Mode: input.Mode, Profile: input.Profile, RebuildMissing: input.RebuildMissing, Meta: m, ApplicationID: app.ID, ConnectionID: input.ConnectionID, Workflow: input.Workflow, ImageRepository: input.ImageRepository, WorkflowRef: input.WorkflowRef, Inputs: input.Inputs}
		st.ComponentBuilds = append(st.ComponentBuilds, v)
		return v, m, nil
	case "configure_environment":
		var input struct {
			GitOpsMode    string `json:"gitops_mode"`
			EnvironmentID string `json:"environment_id"`
			ApplicationID string `json:"application_id"`
			Purpose       string `json:"purpose"`
			ConnectionID  string `json:"connection_id"`
			RepositoryID  string `json:"repository_id"`
			Ref           string `json:"ref"`
			Path          string `json:"path"`
			ImageField    string `json:"image_field"`
			DigestField   string `json:"digest_field"`
			AllowDeploy   bool   `json:"allow_deploy"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		env := environmentByID(st, input.EnvironmentID)
		app := applicationByID(st, input.ApplicationID)
		if env == nil || app == nil || env.ProductID != c.ProductID || app.ProductID != c.ProductID || domain.ComponentKind(*app) != "APPLICATION" {
			return nil, m, invalid("environment and application must belong to product")
		}
		binding := repositoryBinding(st, input.RepositoryID)
		if binding == nil || binding.ProductID != c.ProductID || binding.Role != "GITOPS" || binding.ConnectionID != input.ConnectionID {
			return nil, m, invalid("explicit GITOPS repository and its connection required")
		}
		if _, e := scopedConnection(st, input.ConnectionID, c.ProductID); e != nil {
			return nil, m, e
		}
		if !slices.Contains([]string{"DEV", "TEST", "PROD"}, input.Purpose) || !safeBranch(input.Ref) || input.Path == "" || path.IsAbs(input.Path) || path.Clean(input.Path) != input.Path || strings.HasPrefix(input.Path, "../") || input.ImageField == "" {
			return nil, m, invalid("explicit DEV/TEST/PROD purpose with ref, clean relative path and image_field required")
		}
		if input.GitOpsMode == "" {
			input.GitOpsMode = "DIRECT"
		}
		if input.GitOpsMode != "DIRECT" && input.GitOpsMode != "PR" {
			return nil, m, invalid("gitops_mode must be DIRECT or PR")
		}
		v := domain.EnvironmentBinding{GitOpsMode: input.GitOpsMode, Meta: m, EnvironmentID: input.EnvironmentID, ApplicationID: input.ApplicationID, Purpose: input.Purpose, ConnectionID: input.ConnectionID, RepositoryID: input.RepositoryID, Ref: input.Ref, Path: input.Path, ImageField: input.ImageField, DigestField: input.DigestField, AllowDeploy: input.AllowDeploy}
		st.EnvironmentBindings = append(st.EnvironmentBindings, v)
		return v, m, nil
	case "refresh_integration_git":
		var input struct{}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		in := integration(st, c.IntegrationID)
		if in == nil {
			return nil, m, missing("integration", c.IntegrationID)
		}
		if in.ProductID != c.ProductID {
			return nil, m, invalid("integration must belong to product")
		}
		if existing := pendingRefresh(st, "REFRESH_GIT", c.ProductID, in.ID, "", "", ""); existing != nil {
			return *existing, existing.Meta, nil
		}
		v := domain.ExternalOperation{Meta: m, Kind: "REFRESH_GIT", IntegrationID: in.ID, Status: "PENDING", RequestedBy: c.Actor, Phase: "OBSERVE", NextAttemptAt: m.CreatedAt}
		st.Operations = append(st.Operations, v)
		return v, m, nil
	case "refresh_repository_git":
		var input struct {
			RepositoryID string `json:"repository_id"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		if input.RepositoryID == "" {
			return nil, m, invalid("repository_id required")
		}
		binding := repositoryBinding(st, input.RepositoryID)
		if binding == nil || binding.ProductID != c.ProductID || !repositoryGitInventoryRole(binding.Role) {
			return nil, m, invalid("attached code repository required")
		}
		if _, e := scopedConnection(st, binding.ConnectionID, c.ProductID); e != nil {
			return nil, m, e
		}
		if existing := pendingRefresh(st, "REFRESH_REPOSITORY_GIT", c.ProductID, "", input.RepositoryID, "", ""); existing != nil {
			return *existing, existing.Meta, nil
		}
		v := domain.ExternalOperation{Meta: m, Kind: "REFRESH_REPOSITORY_GIT", RepositoryID: input.RepositoryID, Status: "PENDING", RequestedBy: c.Actor, Phase: "SCAN", NextAttemptAt: m.CreatedAt}
		st.Operations = append(st.Operations, v)
		return v, m, nil
	case "deploy_integration", "deploy_existing_artifact":
		var input struct {
			RequestKey     string `json:"request_key"`
			ArtifactID     string `json:"artifact_id"`
			EnvironmentID  string `json:"environment_id"`
			ApplicationID  string `json:"application_id"`
			RevisionID     string `json:"revision_id"`
			ExpectedDigest string `json:"expected_digest"`
		}
		if e := decode(c.Data, &input); e != nil {
			return nil, m, e
		}
		requestHash := workerconfig.Fingerprint(struct {
			Action, Integration, Actor string
			Data                       any
		}{c.Action, c.IntegrationID, c.Actor, input})
		if input.RequestKey != "" {
			if !workerRequestKey.MatchString(input.RequestKey) {
				return nil, m, invalid("invalid delivery request_key")
			}
			for _, previous := range st.Operations {
				if previous.Kind == "DEPLOY" && previous.IntegrationID == c.IntegrationID && previous.RequestKey == input.RequestKey {
					if previous.RequestHash != requestHash {
						return nil, m, invalid("conflicting delivery request replay")
					}
					return previous, previous.Meta, nil
				}
			}
		}
		in := integration(st, c.IntegrationID)
		if in == nil {
			return nil, m, missing("integration", c.IntegrationID)
		}
		if input.ApplicationID == "" {
			candidates := map[string]bool{}
			for _, binding := range st.EnvironmentBindings {
				if binding.EnvironmentID == input.EnvironmentID && binding.ProductID == in.ProductID {
					candidates[binding.ApplicationID] = true
				}
			}
			if len(candidates) != 1 {
				return nil, m, invalid("application_id required when environment has multiple components")
			}
			for appID := range candidates {
				input.ApplicationID = appID
			}
		}
		app := applicationByID(st, input.ApplicationID)
		env := environmentByID(st, input.EnvironmentID)
		if app == nil || app.ProductID != in.ProductID || env == nil || env.ProductID != in.ProductID || domain.ComponentKind(*app) != "APPLICATION" {
			return nil, m, invalid("component and environment must belong to integration product")
		}
		if e := reservationFree(st, env.ID); e != nil {
			return nil, m, e
		}
		if len(in.Repositories) > 0 && !slices.Contains(in.Repositories, app.RepositoryID) {
			return nil, m, invalid("component repository not in integration scope")
		}
		f := feature(st, in.FeatureID)
		if f != nil && len(f.Repositories) > 0 && !slices.Contains(f.Repositories, app.RepositoryID) {
			return nil, m, invalid("component repository not in feature scope")
		}
		revision := revisionByID(st, input.RevisionID)
		if input.RevisionID != "" && (revision == nil || revision.IntegrationID != in.ID || revision.RepositoryID != app.RepositoryID) {
			return nil, m, invalid("revision must match integration and component repository")
		}
		if revision == nil {
			branch := ""
			for _, b := range in.Branches {
				if b.RepositoryID == app.RepositoryID {
					if branch != "" && branch != b.Name {
						return nil, m, invalid("bind one source branch for deployment")
					}
					branch = b.Name
				}
			}
			if branch == "" {
				for n := len(st.IntegrationRevisions) - 1; n >= 0; n-- {
					r := st.IntegrationRevisions[n]
					if r.IntegrationID == in.ID && r.RepositoryID == app.RepositoryID {
						branch = r.Branch
						break
					}
				}
			}
			if branch == "" {
				return nil, m, invalid("bind an integration branch before deployment")
			}
			revision = &domain.IntegrationRevision{Meta: domain.Meta{ProductID: in.ProductID, FeatureID: in.FeatureID}, IntegrationID: in.ID, RepositoryID: app.RepositoryID, Branch: branch}
		}

		build := componentBuild(st, app.ID)
		target := environmentBinding(st, env.ID, app.ID)
		source := repositoryBinding(st, app.RepositoryID)
		if build == nil || target == nil || source == nil || target.Purpose != "DEV" || !target.AllowDeploy {
			return nil, m, invalid("component build and explicit enabled DEV mapping required")
		}
		if build.Mode == "NATIVE" && (nativeQuarantined(st, in.ProductID) || c.Action != "deploy_existing_artifact" && build.Native == nil || target.GitOpsMode != "PR") {
			return nil, m, invalid("native requires existing artifact and GitOps pull request; automatic builds disabled")
		}
		gitops := repositoryBinding(st, target.RepositoryID)
		sc, e := scopedConnection(st, build.ConnectionID, in.ProductID)
		if e != nil {
			return nil, m, e
		}
		gc, e := scopedConnection(st, target.ConnectionID, in.ProductID)
		if e != nil {
			return nil, m, e
		}
		if gitops != nil && (strings.Contains(repositoryLocator(st, *source), "/") || strings.Contains(repositoryLocator(st, *gitops), "/")) {
			return nil, m, invalid("discover provider repositories before deployment to pin numeric repository identities")
		}
		if gitops == nil {
			return nil, m, invalid("GITOPS repository binding missing")
		}
		if input.ExpectedDigest != "" && !regexp.MustCompile(`^sha256:[a-f0-9]{64}$`).MatchString(input.ExpectedDigest) {
			return nil, m, invalid("expected_digest requires sha256 digest")
		}
		for _, op := range st.Operations {
			if op.Kind == "DEPLOY" && op.EnvironmentID == env.ID && op.ApplicationID == app.ID && !terminalOperation(op.Status) {
				return nil, m, invalid("deployment already active for environment/component")
			}
		}
		inputs := map[string]string{}
		for k, v := range build.Inputs {
			inputs[k] = v
		}
		request := delivery.BuildRequest{Repository: repositoryLocator(st, *source), Workflow: build.Workflow, Ref: build.WorkflowRef, SourceSHA: revision.HeadCommit, ImageTag: "rcp-" + revision.HeadCommit, OperationID: m.ID, Inputs: inputs, RequestedAt: m.CreatedAt}
		if request.Ref == "" {
			request.Ref = source.DefaultBranch
		}
		request.Inputs["source_sha"] = revision.HeadCommit
		request.Inputs["image_tag"] = request.ImageTag
		request.Inputs["operation_id"] = m.ID
		request.Inputs["image_repository"] = build.ImageRepository
		snapshot := &domain.DeliverySnapshot{Revision: *revision, Application: *app, Build: *build, Target: *target, Environment: *env, Source: *source, GitOps: *gitops, SourceConnection: sc.Config, GitOpsConnection: gc.Config, BuildRequest: request, GitOpsRequest: delivery.GitOpsRequest{Repository: repositoryLocator(st, *gitops), Ref: target.Ref, Path: target.Path, ImageRepository: build.ImageRepository, ImageField: target.ImageField, DigestField: target.DigestField}}
		v := domain.ExternalOperation{RequestKey: input.RequestKey, RequestHash: requestHash, Meta: m, Kind: "DEPLOY", IntegrationID: in.ID, EnvironmentID: env.ID, ApplicationID: app.ID, Status: "PENDING", RequestedBy: c.Actor, Phase: "PREFLIGHT", Snapshot: snapshot, ExpectedDigest: input.ExpectedDigest, NextAttemptAt: time.Now().UTC()}
		if c.Action == "deploy_existing_artifact" {
			known, err := validatedExistingArtifact(st, input.ArtifactID, in.ProductID, app.ID, app.RepositoryID, revision.HeadCommit, build.ImageRepository)
			if err != nil {
				return nil, m, err
			}
			if build.Mode == "NATIVE" {
				if known.Native == nil || known.Native.Profile != build.Profile {
					return nil, m, invalid("native artifact profile mismatch")
				}
			} else if known.Native != nil {
				return nil, m, invalid("native artifact requires native component mode")
			}
			if input.ExpectedDigest != "" && input.ExpectedDigest != known.Digest {
				return nil, m, invalid("expected digest differs from selected artifact")
			}
			v.ExistingArtifact = known
			v.ExpectedDigest = known.Digest
		} else if input.ArtifactID != "" {
			return nil, m, invalid("artifact_id requires deploy_existing_artifact")
		}
		if build.Mode == "NATIVE" && c.Action == "deploy_integration" {
			native, err := s.freezeNative(in.ProductID, *app, *build, m.CreatedAt)
			if err != nil {
				return nil, m, err
			}
			v.Native = native
		}
		st.Operations = append(st.Operations, v)
		return v, m, nil
	}
	return nil, m, invalid("unknown external command")
}
