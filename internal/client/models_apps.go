package client

// Apps (ADR 0058). Field names follow platform/control-plane/openapi.json.

type AppGithubIn struct {
	Repo       string `json:"repo"`
	Branch     string `json:"branch"`
	RootDir    string `json:"root_dir"`
	AutoDeploy bool   `json:"auto_deploy"`
}

type AppGithubPatch struct {
	Branch     *string `json:"branch,omitempty"`
	RootDir    *string `json:"root_dir,omitempty"`
	AutoDeploy *bool   `json:"auto_deploy,omitempty"`
}

// AppProcessIn is a process to add (PUT) or change (PATCH); only set fields are sent.
type AppProcessIn struct {
	Size              *string  `json:"size,omitempty"`
	Replicas          *int64   `json:"replicas,omitempty"`
	Autoscale         *bool    `json:"autoscale,omitempty"`
	MinReplicas       *int64   `json:"min_replicas,omitempty"`
	MaxReplicas       *int64   `json:"max_replicas,omitempty"`
	AutoscaleMetric   *string  `json:"autoscale_metric,omitempty"`
	AutoscaleTarget   *int64   `json:"autoscale_target,omitempty"`
	Command           []string `json:"command,omitempty"`
	Port              *int64   `json:"port,omitempty"`
	HealthPath        *string  `json:"health_path,omitempty"`
	Schedule          *string  `json:"schedule,omitempty"`
	ConcurrencyPolicy *string  `json:"concurrency_policy,omitempty"`
	TimeoutSeconds    *int64   `json:"timeout_seconds,omitempty"`
}

type AppIn struct {
	Name                 string            `json:"name"`
	Description          string            `json:"description"`
	Tags                 map[string]string `json:"tags"`
	Region               *string           `json:"region,omitempty"`
	Zone                 *string           `json:"zone,omitempty"`
	VPCID                *string           `json:"vpc_id,omitempty"`
	SubnetID             *string           `json:"subnet_id,omitempty"`
	Image                *string           `json:"image,omitempty"`
	Github               *AppGithubIn      `json:"github,omitempty"`
	RegistryCredentialID *string           `json:"registry_credential_id,omitempty"`
	Web                  *AppProcessIn     `json:"web,omitempty"`
	Worker               *AppProcessIn     `json:"worker,omitempty"`
	Cron                 *AppProcessIn     `json:"cron,omitempty"`
	Env                  map[string]string `json:"env,omitempty"`
}

type AppPatch struct {
	Description *string            `json:"description,omitempty"`
	Tags        *map[string]string `json:"tags,omitempty"`
	AutoDeploy  *bool              `json:"auto_deploy,omitempty"`
	Github      *AppGithubPatch    `json:"github,omitempty"`
}

// AppDeploymentIn makes a new release. Omitted credential keeps the app's.
type AppDeploymentIn struct {
	Image                *string `json:"image,omitempty"`
	RegistryCredentialID *string `json:"registry_credential_id,omitempty"`
}

type AppEnvIn struct {
	Set   map[string]string `json:"set,omitempty"`
	Unset []string          `json:"unset,omitempty"`
}

type AppDatabaseAttachIn struct {
	DatabaseID string `json:"database_id"`
	Password   string `json:"password"`
}

type AppDomainIn struct {
	Hostname string `json:"hostname"`
}

type AppDomain struct {
	ID            string  `json:"id"`
	Hostname      string  `json:"hostname"`
	Kind          string  `json:"kind"`
	Status        string  `json:"status"`
	StatusReason  string  `json:"status_reason"`
	Verified      bool    `json:"verified"`
	CNAMETarget   *string `json:"cname_target"`
	CertificateID *string `json:"certificate_id"`
}

type AppProcess struct {
	Type              string   `json:"type"`
	Command           []string `json:"command"`
	Size              string   `json:"size"`
	Replicas          int64    `json:"replicas"`
	Autoscale         bool     `json:"autoscale"`
	MinReplicas       int64    `json:"min_replicas"`
	MaxReplicas       int64    `json:"max_replicas"`
	AutoscaleMetric   string   `json:"autoscale_metric"`
	AutoscaleTarget   int64    `json:"autoscale_target"`
	Port              *int64   `json:"port"`
	HealthPath        *string  `json:"health_path"`
	Schedule          *string  `json:"schedule"`
	ConcurrencyPolicy *string  `json:"concurrency_policy"`
	TimeoutSeconds    *int64   `json:"timeout_seconds"`
}

type AppRelease struct {
	ID     string `json:"id"`
	Number int64  `json:"number"`
	Image  string `json:"image"`
}

type App struct {
	Meta
	Region               string       `json:"region"`
	Zone                 *string      `json:"zone"`
	VPCID                string       `json:"vpc_id"`
	SubnetID             string       `json:"subnet_id"`
	Source               string       `json:"source"`
	Image                string       `json:"image"`
	GithubRepo           string       `json:"github_repo"`
	GithubBranch         string       `json:"github_branch"`
	RootDir              string       `json:"root_dir"`
	AutoDeploy           bool         `json:"auto_deploy"`
	RegistryCredentialID *string      `json:"registry_credential_id"`
	URL                  string       `json:"url"`
	Hostname             string       `json:"hostname"`
	EnvKeys              []string     `json:"env_keys"`
	Processes            []AppProcess `json:"processes"`
	DatabaseID           *string      `json:"database_id"`
	Domains              []AppDomain  `json:"domains"`
	Release              *AppRelease  `json:"release"`
	ServingRelease       *int64       `json:"serving_release"`
}

// Process returns the process of that type, or nil.
func (a *App) Process(kind string) *AppProcess {
	for i := range a.Processes {
		if a.Processes[i].Type == kind {
			return &a.Processes[i]
		}
	}
	return nil
}
