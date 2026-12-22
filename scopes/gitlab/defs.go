package gitlab

const gitlabOwnerPermission int = 50
const gitlabMaintainerPermission int = 40
const gitlabDeveloperPermission int = 30
const gitlabDefaultGroupMemberMaintainer string = "default_group_member_maintainer"
const gitlabDefaultGroupMemberDeveloper string = "default_group_member_developer"
const gitlabDefaultGroupMemberOwner string = "default_group_member_owner"
const gitlabDefaultGroupMember string = "default_group_member"

type gitlab struct {
	token      string
	apiURL     string
	mirror     GitlabMirrorOptions
	exclusions GitlabExclusionsConfig
}

type Gitlab interface {
	CreateEnvs(string, string, string) error
	ListEnvs(string, string) error
	DeleteEnvs(string, string) error
	CreateProject(ProjectRequest) (int, error)
	CreateSubgroup(string, string, *int) (int, error)
	CreateGroup(string, string, string) (int, error)
	GroupSettingsDrift(int) ([]GroupDrift, error)
	ApplyGroupSettings([]GroupDrift, *chan string) error
	BulkSettings(*chan string) error
	Deprovisioning(string, bool) error
	UpdateMirroring() error
	ListGroupAccessTokens(int) error
	CreateMirror([]int) error
	CreateSchedule([]int) error
	UpdateSchedule([]int, bool) error
	UpdateCleanUpPolicy(string) error
}

type GitlabMirrorOptions struct {
	Token     string `mapstructure:"token"`
	ApiURL    string `mapstructure:"api_url"`
	GroupPath string `mapstructure:"group_path"`
	Username  string `mapstructure:"username"`
	Password  string `mapstructure:"password"`
	GroupID   int    `mapstructure:"group_id"`
}

type GitlabExclusionsConfig struct {
	CleanupPolicies []int `mapstructure:"cleanup_policies"`
	GroupSettings   []int `mapstructure:"group_settings"`
}

type gitlabCreateMirrorRequest struct {
	Enabled               bool   `json:"enabled"`
	URL                   string `json:"url"`
	OnlyProtectedBranched bool   `json:"only_protected_branches"`
}

type gitlabMirrorResponse struct {
	ID      int    `json:"id"`
	Enabled bool   `json:"enabled"`
	Url     string `json:"url"`
}

type gitlabDefaultUser struct {
	tipology   string
	permission int
}

type gitlabCreateSubgroupRequest struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	ParentID   *int   `json:"parent_id"`
	Visibility string `json:"visibility"`
}

type gitlabSubgroupResponse struct {
	ID         int    `json:"id"`
	Visibility string `json:"visibility"`
}

// Single source of truth for group creation and for the bulk enforcement
// A nil field means "declared but not managed", distinct from a real false
type groupSettings struct {
	MentionsDisabled      *bool   `json:"mentions_disabled,omitempty"`
	RequireTwoFactorAuth  *bool   `json:"require_two_factor_authentication,omitempty"`
	TwoFactorGracePeriod  *int    `json:"two_factor_grace_period,omitempty"`
	RequestAccessEnabled  *bool   `json:"request_access_enabled,omitempty"`
	ProjectCreationLevel  *string `json:"project_creation_level,omitempty"`
	SubgroupCreationLevel *string `json:"subgroup_creation_level,omitempty"`
}

var defaultGroupSettings = groupSettings{
	MentionsDisabled:      ptr(true),
	RequireTwoFactorAuth:  ptr(true),
	TwoFactorGracePeriod:  ptr(48),
	RequestAccessEnabled:  ptr(true),
	ProjectCreationLevel:  ptr("maintainer"),
	SubgroupCreationLevel: ptr("owner"),
}

func ptr[T any](value T) *T {
	return &value
}

type groupLabel struct {
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// Managed on top-level groups only: subgroups and their projects inherit group labels
var defaultGroupLabels = []groupLabel{
	{
		Name:        "security::risk-accepted",
		Color:       "#d9534f",
		Description: "Dependency audits do not block the merge. Comment the advisory and the remediation plan on the merge request.",
	},
	{
		Name:        "ci::skip-tests",
		Color:       "#f0ad4e",
		Description: "The test job is skipped. Only for merge requests that change the pipeline itself.",
	},
}

type gitlabLabelResponse struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
}

// An ID of zero means the label is missing and must be created
type LabelDrift struct {
	ID    int
	Label groupLabel
}

// From holds the previous values, for the dry-run report only
type GroupDrift struct {
	ID       int
	FullPath string
	Changes  map[string]any
	From     map[string]any
	Labels   []LabelDrift
}

type gitlabCreateProjectRequest struct {
	Name                             string `json:"name"`
	Path                             string `json:"path"`
	Visibility                       string `json:"visibility"`
	NamespaceID                      int    `json:"namespace_id"`
	MergeMethod                      string `json:"merge_method"`
	LFSEnabled                       bool   `json:"lfs_enabled"`
	SharedRunnersEnabled             bool   `json:"shared_runners_enabled"`
	InitializeWithReadME             bool   `json:"initialize_with_readme"`
	SquashOption                     string `json:"squash_option"`
	PackagesEnabled                  bool   `json:"packages_enabled"`
	MirrorTriggerBuilds              bool   `json:"mirror_trigger_builds"`
	BuildsAccessLevel                string `json:"builds_access_level"`
	AnalyticsAccessLevel             string `json:"analytics_access_level"`
	PagesAccessLevel                 string `json:"pages_access_level"`
	ContainerRegistryAccessLevel     string `json:"container_registry_access_level"`
	OperationsAccessLevel            string `json:"operations_access_level"`
	IssuesAccessLevel                string `json:"issues_access_level"`
	MergeRequestAccessLevel          string `json:"merge_request_access_level"`
	ReleasesAccessLevel              string `json:"releases_access_level"`
	EnvironmentsAccessLevel          string `json:"environments_access_level"`
	FeatureFlagsAccessLevel          string `json:"feature_flags_access_level"`
	MonitorAccessLevel               string `json:"monitor_access_level"`
	RepositoryAccessLevel            string `json:"repository_access_level"`
	RequirementsAccessLevel          string `json:"requirements_access_level"`
	InfrastrucureAccessLevel         string `json:"infrastructure_access_level"`
	SecurityAndComplianceAccessLevel string `json:"security_and_compliance_access_level"`
	SnippetsAccessLevel              string `json:"snippets_access_level"`
	WikiAccessLevel                  string `json:"wiki_access_level"`
	ForkingAccessLevel               string `json:"forking_access_level"`
	ModelExperimentAccessLevel       string `json:"model_experiments_access_level"`
	PackageRegistryAccessLevel       string `json:"package_registry_access_level"`
	PackageRegistryEnabled           bool   `json:"package_registry_enabled"`
	OnlyAllowMergeIfPipelineSucceeds bool   `json:"only_allow_merge_if_pipeline_succeeds"`
}

type gitlabAddUserToGroupRequest struct {
	ID          int `json:"id"`
	UserID      int `json:"user_id"`
	AccessLevel int `json:"access_level"`
}

type gitlabProjectResponse struct {
	ID                int    `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
}

type gitlabProjectListVariable struct {
	VariableType     string `json:"variable_type"`
	Key              string `json:"key"`
	Value            string `json:"value"`
	Protected        bool   `json:"protected"`
	Masked           bool   `json:"masked"`
	Raw              bool   `json:"raw"`
	EnvironmentScope string `json:"environment_scope"`
}

type gitlabEntityWithID struct {
	ID int `json:"id"`
}

type gitlabBranchResponse struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
}

type gitlabSetupBranchRequest struct {
	Name             string `json:"name"`
	PushAccessLevel  int    `json:"push_access_level"`
	MergeAccessLevel int    `json:"merge_access_level"`
}

type gitlabUser struct {
	ID       int    `json:"id"`
	Note     string `json:"note"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

type gitlabAccessToken struct {
	Name      string   `json:"name"`
	Scopes    []string `json:"scopes"`
	ExpiresAt string   `json:"expires_at"`
	Revoked   bool     `json:"revoked"`
}

type gitlabMembership struct {
	SourceID   int    `json:"source_id"`
	SourceName string `json:"source_name"`
	SourceType string `json:"source_type"`
}

type gitlabCreateEnvRequest struct {
	VariableType     string `json:"variable_type"`
	Key              string `json:"key"`
	Value            string `json:"value"`
	EnvironmentScope string `json:"environment_scope"`
	Masked           bool   `json:"masked"`
	Protected        bool   `json:"protected"`
}

type ProjectRequest struct {
	Name          string
	Path          string
	Visibility    string
	DefaultBranch string
	Mirror        bool
	SharedRunners bool
	Schedule      bool
	Group         int
}

var defaultGitlabCreatePayload = gitlabCreateProjectRequest{
	MergeMethod:                      "ff",
	Visibility:                       "private",
	LFSEnabled:                       false,
	SharedRunnersEnabled:             false,
	InitializeWithReadME:             true,
	SquashOption:                     "never",
	PackagesEnabled:                  true,
	BuildsAccessLevel:                "enabled",
	AnalyticsAccessLevel:             "enabled",
	PagesAccessLevel:                 "disabled",
	ContainerRegistryAccessLevel:     "enabled",
	OperationsAccessLevel:            "enabled",
	IssuesAccessLevel:                "disabled",
	MergeRequestAccessLevel:          "enabled",
	ReleasesAccessLevel:              "enabled",
	EnvironmentsAccessLevel:          "enabled",
	FeatureFlagsAccessLevel:          "enabled",
	MonitorAccessLevel:               "enabled",
	RepositoryAccessLevel:            "enabled",
	RequirementsAccessLevel:          "disabled",
	InfrastrucureAccessLevel:         "enabled",
	SecurityAndComplianceAccessLevel: "disabled",
	SnippetsAccessLevel:              "enabled",
	WikiAccessLevel:                  "disabled",
	ForkingAccessLevel:               "disabled",
	ModelExperimentAccessLevel:       "disabled",
	PackageRegistryAccessLevel:       "enabled",
	PackageRegistryEnabled:           true,
	OnlyAllowMergeIfPipelineSucceeds: false,
}

var defaultGitlabMirrorCreatePayload = gitlabCreateProjectRequest{
	MergeMethod:                      "ff",
	Visibility:                       "private",
	LFSEnabled:                       false,
	SharedRunnersEnabled:             false,
	InitializeWithReadME:             true,
	SquashOption:                     "never",
	PackagesEnabled:                  false,
	BuildsAccessLevel:                "disabled",
	AnalyticsAccessLevel:             "disabled",
	PagesAccessLevel:                 "disabled",
	ContainerRegistryAccessLevel:     "disabled",
	OperationsAccessLevel:            "disabled",
	IssuesAccessLevel:                "disabled",
	MergeRequestAccessLevel:          "disabled",
	ReleasesAccessLevel:              "disabled",
	EnvironmentsAccessLevel:          "disabled",
	FeatureFlagsAccessLevel:          "disabled",
	MonitorAccessLevel:               "disabled",
	RepositoryAccessLevel:            "enabled",
	RequirementsAccessLevel:          "disabled",
	InfrastrucureAccessLevel:         "disabled",
	SecurityAndComplianceAccessLevel: "disabled",
	SnippetsAccessLevel:              "disabled",
	WikiAccessLevel:                  "disabled",
	ForkingAccessLevel:               "disabled",
	ModelExperimentAccessLevel:       "disabled",
	PackageRegistryAccessLevel:       "disabled",
	PackageRegistryEnabled:           false,
	OnlyAllowMergeIfPipelineSucceeds: false,
}

const projectEndpoint = "/projects"

var defaultProjectDevelopSettings = gitlabSetupBranchRequest{
	Name:             "develop",
	PushAccessLevel:  30,
	MergeAccessLevel: 30,
}

var defaultProjectStagingSettings = gitlabSetupBranchRequest{
	Name:             "staging",
	PushAccessLevel:  0,
	MergeAccessLevel: 30,
}

var defaultCleanUpPolicy = map[string]interface{}{
	"container_expiration_policy_attributes": map[string]interface{}{
		"cadence":         "7d",
		"enabled":         true,
		"keep_n":          1,
		"older_than":      "7d",
		"name_regex":      ".*",
		"name_regex_keep": "",
	},
}

var defaultProtectedTags = map[string]interface{}{
	"allowed_to_create": []map[string]interface{}{
		{
			"access_level": gitlabMaintainerPermission,
		},
	},
	"name": "*",
}

const messageSetDefaultBranch = "Set default branch %s for project #%d"
const messageErrorSetDefaultBranch = "Error on set default branch %s for project #%d: %s"
