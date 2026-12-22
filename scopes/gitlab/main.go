package gitlab

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"opsi/helpers"
	"opsi/helpers/ui"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The request method perform an HTTP call into gitlab instance using
// the APIs endpoints.
func (g *gitlab) request(method string, endpoint string, body any, queryMap map[string]string) ([]byte, error) {
	return helpers.Request(method, g.apiURL+endpoint, body, queryMap, map[string]string{
		"Content-Type":  "application/json",
		"PRIVATE-TOKEN": g.token,
	})
}

func (g *gitlab) mirrorRequest(method string, endpoint string, body any, queryMap map[string]string) ([]byte, error) {
	return helpers.Request(method, g.mirror.ApiURL+endpoint, body, queryMap, map[string]string{
		"Content-Type":  "application/json",
		"PRIVATE-TOKEN": g.mirror.Token,
	})
}

func (g *gitlab) viewGroup(groupID int) (gitlabSubgroupResponse, error) {
	var data gitlabSubgroupResponse
	endpoint := fmt.Sprintf("/groups/%d", groupID)
	response, err := g.request("GET", endpoint, nil, nil)
	if err != nil {
		return data, err
	}

	err = json.Unmarshal(response, &data)

	return data, err
}

func (g *gitlab) enableMirrorForProject(projectID int, projectName string) ([]byte, error) {
	endpoint := fmt.Sprintf("/projects/%d/remote_mirrors", projectID)

	payload := gitlabCreateMirrorRequest{
		Enabled:               true,
		OnlyProtectedBranched: true,
		URL:                   fmt.Sprintf("https://%s:%s@%s/%s.git", g.mirror.Username, g.mirror.Token, g.mirror.GroupPath, projectName),
	}

	return g.request("POST", endpoint, payload, nil)
}

func (g *gitlab) UpdateMirroring() error {
	//Retrieve projects list
	projectsList, err := g.listProjects()

	if err != nil {
		return err
	}

	var projectsIDWithMirroring []int
	var mirroringProjects []gitlabMirrorResponse
	var withoutMirroring []string

	// Filter repositories with a mirror (enabled or not)
	for i, project := range projectsList {
		ui.Progress("Checking mirrors... %d/%d", i+1, len(projectsList))
		mirroringProject, hasMirroring, err := g.checkMirroringExistence(project.ID)
		if err != nil {
			ui.EndProgress()
			return err
		}
		if hasMirroring {
			projectsIDWithMirroring = append(projectsIDWithMirroring, project.ID)
			mirroringProjects = append(mirroringProjects, mirroringProject)
		} else {
			withoutMirroring = append(withoutMirroring, project.PathWithNamespace)
		}
	}

	ui.Step("Checked %d projects: %d with a mirror, %d without",
		len(projectsList), len(projectsIDWithMirroring), len(withoutMirroring))
	if len(withoutMirroring) > 0 {
		ui.Warn("Skipped (no mirror):")
		for _, name := range withoutMirroring {
			ui.Item("%s", ui.Cyan(name))
		}
	}

	//Recreate mirroring
	var failures []error
	updated := 0
	for i := 0; i < len(projectsIDWithMirroring) && i < len(mirroringProjects); i++ {
		projectID := projectsIDWithMirroring[i]
		mirroringProjectID := mirroringProjects[i].ID

		// Resolve the name before deleting, so a malformed URL never
		// leaves the project without mirroring.
		projectName, err := mirrorProjectName(mirroringProjects[i].Url)
		if err != nil {
			ui.Warn("Skipping project %d: %v", projectID, err)
			failures = append(failures, fmt.Errorf("project %d: %w", projectID, err))
			continue
		}

		//Delete current mirroring
		if err := g.deleteMirroring(projectID, mirroringProjectID); err != nil {
			ui.Error("Error when deleting mirroring for %s: %v", projectName, err)
			failures = append(failures, fmt.Errorf("%s: %w", projectName, err))
			continue
		}

		//Create new mirroring
		if err := g.enableMirrorWithRetry(projectID, projectName); err != nil {
			ui.Error("Error when updating mirroring for %s: %v", projectName, err)
			failures = append(failures, fmt.Errorf("%s: %w", projectName, err))
			continue
		}
		updated++
		ui.Success("Mirroring updated for %s", ui.Cyan(projectName))
	}

	ui.Blank()
	ui.Info("Updated %d of %d mirrors, %d failed", updated, len(projectsIDWithMirroring), len(failures))

	return errors.Join(failures...)
}

// CreateMirror sets up the mirroring for existing projects, given by ID.
// Projects are processed independently: failures are reported at the end
// instead of stopping the run.
func (g *gitlab) CreateMirror(projects []int) error {
	var failures []error
	created := 0
	for _, id := range projects {
		name, err := g.createMirrorForProject(id)
		if err != nil {
			ui.Error("Error when creating mirroring for project #%d: %v", id, err)
			failures = append(failures, fmt.Errorf("project #%d: %w", id, err))
			continue
		}
		created++
		ui.Success("Mirroring created for %s", ui.Cyan(name))
	}

	if len(projects) > 1 {
		ui.Blank()
		ui.Info("Created %d of %d mirrors, %d failed", created, len(projects), len(failures))
	}

	return errors.Join(failures...)
}

func (g *gitlab) createMirrorForProject(id int) (string, error) {
	ref := strconv.Itoa(id)

	response, err := g.request("GET", fmt.Sprintf("/projects/%d", id), nil, nil)
	if err != nil {
		return ref, err
	}

	var project struct {
		ID                int    `json:"id"`
		Name              string `json:"name"`
		Path              string `json:"path"`
		PathWithNamespace string `json:"path_with_namespace"`
	}
	if err := json.Unmarshal(response, &project); err != nil {
		return ref, err
	}

	// A project that already has a mirror (enabled or not) is the job
	// of the update command, not of this one.
	_, hasMirror, err := g.checkMirroringExistence(project.ID)
	if err != nil {
		return project.PathWithNamespace, err
	}
	if hasMirror {
		return project.PathWithNamespace, errors.New("the project already has a mirror, use `opsi gitlab mirror update`")
	}

	// Create the destination project only when it is not there yet.
	if !g.mirrorProjectExists(project.Path) {
		if err := g.setupMirrorProject(project.Name, project.Path, g.mirror.GroupID); err != nil {
			return project.PathWithNamespace, fmt.Errorf("cannot create the mirror project: %w", err)
		}
	}

	if err := g.enableMirrorWithRetry(project.ID, project.Path); err != nil {
		return project.PathWithNamespace, err
	}

	return project.PathWithNamespace, nil
}

// mirrorProjectExists checks the destination project on the mirror instance.
// group_path is "host/group[/subgroup]" so the host is stripped.
func (g *gitlab) mirrorProjectExists(path string) bool {
	parts := strings.SplitN(g.mirror.GroupPath, "/", 2)
	if len(parts) < 2 {
		return false
	}

	fullPath := parts[1] + "/" + path
	_, err := g.mirrorRequest("GET", "/projects/"+url.PathEscape(fullPath), nil, nil)

	return err == nil
}

// mirrorProjectName extracts the repository name from a mirror URL
// like https://user:token@host/group/name.git
func mirrorProjectName(mirrorURL string) (string, error) {
	re := regexp.MustCompile(`\/([^\/]+)\.git$`)
	matches := re.FindStringSubmatch(mirrorURL)
	if len(matches) < 2 {
		return "", fmt.Errorf("cannot extract project name from mirror url")
	}
	return matches[1], nil
}

const mirrorMaxAttempts = 3

var mirrorRetryDelay = 2 * time.Second

// enableMirrorWithRetry retries the mirror creation with a growing delay.
func (g *gitlab) enableMirrorWithRetry(projectID int, projectName string) error {
	var err error
	for attempt := 1; attempt <= mirrorMaxAttempts; attempt++ {
		if _, err = g.enableMirrorForProject(projectID, projectName); err == nil {
			return nil
		}
		if attempt < mirrorMaxAttempts {
			ui.Warn("Attempt %d/%d failed for %s, retrying...", attempt, mirrorMaxAttempts, projectName)
			time.Sleep(time.Duration(attempt) * mirrorRetryDelay)
		}
	}
	return err
}

func (g *gitlab) listProjects() ([]gitlabProjectResponse, error) {
	ui.Progress("Retrieving projects list...")
	var allProjects []gitlabProjectResponse
	nextPage := 1
	perPage := 100

	for {
		// Construct the URL with pagination parameters
		endpoint := fmt.Sprintf("/projects?per_page=%d&page=%d&simple=true", perPage, nextPage)

		// Make the request
		response, err := g.request("GET", endpoint, nil, nil)
		if err != nil {
			return nil, err
		}

		// Parse the response and append projects to the list
		var projects []gitlabProjectResponse
		if err := json.Unmarshal(response, &projects); err != nil {
			return nil, err
		}
		allProjects = append(allProjects, projects...)
		ui.Progress("Retrieving projects list... %d", len(allProjects))

		// Check if there are more pages
		nextPage++
		if len(projects) < perPage {
			break // No more pages
		}
	}

	ui.Step("Retrieved %d projects", len(allProjects))

	return allProjects, nil
}

// checkMirroringExistence reports whether the project has a remote mirror.
func (g *gitlab) checkMirroringExistence(projectID int) (gitlabMirrorResponse, bool, error) {
	endpoint := fmt.Sprintf("/projects/%d/remote_mirrors", projectID)
	response, err := g.request("GET", endpoint, nil, nil)

	if err != nil {
		return gitlabMirrorResponse{}, false, err
	}

	// Parse the response to check if mirroring is enabled
	// Assuming the response contains JSON with a field indicating mirroring status
	var projectRemoteMirrors []gitlabMirrorResponse
	err = json.Unmarshal(response, &projectRemoteMirrors)
	if err != nil {
		return gitlabMirrorResponse{}, false, err
	}

	// Mirrors turned off by GitLab (e.g. when maintainers cannot manage
	// mirroring) are still mirrors to recreate: prefer an enabled one,
	// otherwise take the first.
	for _, projectRemoteMirror := range projectRemoteMirrors {
		if projectRemoteMirror.Enabled {
			return projectRemoteMirror, true, nil
		}
	}
	if len(projectRemoteMirrors) > 0 {
		return projectRemoteMirrors[0], true, nil
	}

	return gitlabMirrorResponse{}, false, nil
}

func (g *gitlab) deleteMirroring(projectID int, mirroringProjectID int) error {
	endpoint := fmt.Sprintf("/projects/%d/remote_mirrors/%d", projectID, mirroringProjectID)
	_, err := g.request("DELETE", endpoint, nil, nil)

	return err
}

func (g *gitlab) listUsers(filters map[string]string) ([]gitlabUser, error) {
	// Take the users
	response, err := g.request("GET", "/users", nil, filters)
	if err != nil {
		return nil, err
	}

	// Convert the output of the response in
	// an usable structure of data.
	var listOfUsers []gitlabUser
	err = json.Unmarshal(response, &listOfUsers)

	return listOfUsers, err
}

func (g *gitlab) listDefaultUsers(tipology string) ([]gitlabUser, error) {
	users, err := g.listUsers(map[string]string{"per_page": "100"})
	if err != nil {
		return nil, err
	}

	leadUsers := []gitlabUser{}
	for _, user := range users {
		if strings.EqualFold(tipology, user.Note) {
			leadUsers = append(leadUsers, user)
		}
	}

	return leadUsers, nil
}

func (g *gitlab) addUserToGroup(groupID int, userID int, accessLevel int) error {
	// Create the payload for the request
	payload := gitlabAddUserToGroupRequest{
		ID:          groupID,
		UserID:      userID,
		AccessLevel: accessLevel,
	}

	// Make the endpoint
	endpoint := fmt.Sprintf("/groups/%d/members", groupID)

	// Perform the request
	_, err := g.request("POST", endpoint, payload, nil)
	return err
}

// Take the list of variables for the specified project ID.
// Also, the output will be filtered for the environment provided.
func (g *gitlab) listVariables(projectID string, env string) ([]gitlabProjectListVariable, error) {
	response, err := g.request("GET", fmt.Sprintf("/projects/%s/variables", projectID), nil, nil)
	if err != nil {
		return nil, err
	}

	// Convert the output of the response in
	// an usable structure of data.
	var listOfVariables []gitlabProjectListVariable
	err = json.Unmarshal(response, &listOfVariables)
	if err != nil {
		return nil, err
	}

	// Check the environement.
	// If the environment variable provided
	// is all or a wildcard return the list without
	// filtering.
	if env == "all" || env == "*" {
		return listOfVariables, nil
	}

	// Otherwise filter the variables by the
	// environment provided.
	listOfVariablesFiltered := []gitlabProjectListVariable{}
	for _, variable := range listOfVariables {
		if variable.EnvironmentScope == env {
			listOfVariablesFiltered = append(listOfVariablesFiltered, variable)
		}
	}

	return listOfVariablesFiltered, nil
}

// This is a recursive function for move through the paginated endpoint of
// lists. The only way to perform this action is to iterate the endpoint
// until the list of project is empty.
func (g *gitlab) walkThroughRequest(endpoint string, entities []gitlabEntityWithID, page int) ([]gitlabEntityWithID, error) {
	// Convert the page numeric value to integer.
	// This is required because the query params structure accept
	// a map of string of strings.
	pageAsString := strconv.Itoa(page)

	// Perform the paginated http call.
	listAsBytes, err := g.request("GET", endpoint, nil, map[string]string{
		"page": pageAsString,
	})
	if err != nil {
		ui.EndProgress()
		return entities, err
	}

	// Convert the response of the http call into a usable structure data.
	var list []gitlabEntityWithID
	err = json.Unmarshal(listAsBytes, &list)
	if err != nil {
		ui.EndProgress()
		return entities, err
	}

	// If the list obtained is empty return the list of the items collected until now.
	if len(list) == 0 {
		ui.Step("Retrieved %d items from %s", len(entities), ui.Cyan(strings.TrimPrefix(endpoint, "/")))
		return entities, nil
	}

	// Increase pagination
	page = page + 1

	// Otherwise continue to iterate the items of the next page.
	entities = append(entities, list...)
	ui.Progress("Retrieving %s... %d", strings.TrimPrefix(endpoint, "/"), len(entities))
	return g.walkThroughRequest(endpoint, entities, page)
}

func (g *gitlab) reSetupBranch(projectID int, branch gitlabSetupBranchRequest) error {
	// Create the endpoint
	endpoint := fmt.Sprintf("/projects/%d/protected_branches/%s", projectID, branch.Name)

	// Delete the branch for the specific project
	g.request("DELETE", endpoint, nil, nil)

	return g.setupBranch(projectID, branch)
}

func (g *gitlab) setupBranch(projectID int, branch gitlabSetupBranchRequest) error {
	// Create the branch using the correct settings
	_, err := g.request("POST", fmt.Sprintf("/projects/%d/protected_branches", projectID), nil, map[string]string{
		"name":               branch.Name,
		"push_access_level":  strconv.Itoa(branch.PushAccessLevel),
		"merge_access_level": strconv.Itoa(branch.MergeAccessLevel),
	})

	return err
}

func (g *gitlab) createBranch(projectID int, branchPayload map[string]string) error {
	endpoint := fmt.Sprintf("/projects/%d/repository/branches", projectID)
	_, err := g.request("POST", endpoint, nil, branchPayload)
	return err
}

func (g *gitlab) setDefaultBranch(projectID int, branch string) error {
	var putPayload = map[string]interface{}{
		"default_branch":                branch,
		"ci_forward_deployment_enabled": false,
		"service_desk_enabled":          false,
	}

	_, err := g.request("PUT", fmt.Sprintf("/projects/%d", projectID), putPayload, nil)

	return err
}

func (g *gitlab) UpdateCleanUpPolicy(projectID string) error {
	var err error
	if projectID != "" {
		id, err := strconv.Atoi(projectID)

		if err != nil {
			return err
		}

		err = g.applyCleanUpPolicy(id)
		if err != nil {
			return err
		}
	} else {
		projectsList, err := g.listProjects()

		if err != nil {
			return err
		}
		for _, project := range projectsList {
			err := g.applyCleanUpPolicy(project.ID)
			if err != nil {
				return err
			}
		}
	}

	return err
}

// Function to check if an array contains an element
func (g *gitlab) contains(array []int, item int) (bool, error) {
	for i := 0; i < len(array); i++ {
		// check
		if array[i] == item {
			return true, nil
		}
	}
	return false, nil
}

// Apply a cleanUP policy on gitlab project.
func (g *gitlab) applyCleanUpPolicy(projectID int) error {
	isExcluded, err := g.contains(g.exclusions.CleanupPolicies, projectID)
	if !isExcluded {
		_, err = g.request("PUT", fmt.Sprintf("/projects/%d", projectID), defaultCleanUpPolicy, nil)
		ui.Success("Cleanup policy updated for the project with ID %d", projectID)
	} else {
		ui.Warn("Cleanup policy not updated for the project with ID %d", projectID)
	}

	return err
}

// Set protected tags
func (g *gitlab) setupTag(projectID int) error {
	_, err := g.request("POST", fmt.Sprintf("/projects/%d/protected_tags", projectID), defaultProtectedTags, nil)

	return err
}

func (g *gitlab) createProject(options ProjectRequest) (gitlabProjectResponse, error) {
	var project gitlabProjectResponse

	payload := defaultGitlabCreatePayload
	payload.Visibility = options.Visibility
	payload.Name = options.Name
	payload.Path = options.Path
	payload.NamespaceID = options.Group
	payload.SharedRunnersEnabled = options.SharedRunners

	bodyResponse, err := g.request("POST", projectEndpoint, payload, nil)
	if err != nil {
		return project, err
	}

	// Read the response
	err = json.Unmarshal(bodyResponse, &project)
	return project, err
}

func (g *gitlab) createMirrorProject(options ProjectRequest) (gitlabProjectResponse, error) {
	var project gitlabProjectResponse

	payload := defaultGitlabMirrorCreatePayload
	payload.Name = options.Name
	payload.Path = options.Path
	payload.NamespaceID = options.Group

	bodyResponse, err := g.mirrorRequest("POST", projectEndpoint, payload, nil)
	if err != nil {
		return project, err
	}

	// Read the response
	err = json.Unmarshal(bodyResponse, &project)
	return project, err
}

func (g *gitlab) setupMirrorProject(name string, path string, groupID int) error {
	mirrorRequest := ProjectRequest{
		Name:  name,
		Path:  path,
		Group: groupID,
	}

	mirrorProject, err := g.createMirrorProject(mirrorRequest)
	if err != nil {
		return err
	}

	// Sleep because sometimes the repo seems not completed yet.
	// and the next call explode!!
	time.Sleep(2 * time.Second)

	endpoint := fmt.Sprintf("/projects/%d/protected_branches/main", mirrorProject.ID)
	payload := map[string]interface{}{
		"allow_force_push": true,
	}

	_, err = g.mirrorRequest("PATCH", endpoint, payload, nil)
	return err
}

func (g *gitlab) CreateProject(options ProjectRequest) (int, error) {
	// Take the group informations
	groupDetail, err := g.viewGroup(options.Group)
	if err != nil {
		return 0, err
	}

	// Inherit some attributes from the group
	if options.Visibility == "" {
		options.Visibility = groupDetail.Visibility
	}

	// Create the project
	projectRequest := options
	project, err := g.createProject(projectRequest)
	if err != nil {
		return 0, err
	}

	// Prepare an array of branches.
	// The branches contained in this array will be created
	// along the default branch.
	branches := []map[string]string{
		{
			"branch": "staging",
			"ref":    options.DefaultBranch,
		},
		{
			"branch": "develop",
			"ref":    "staging",
		},
	}

	// Perform the request for create the branch
	for _, branch := range branches {
		err = g.createBranch(project.ID, branch)
		if err != nil {
			return 0, err
		}
	}

	// Set the default branch of the project
	err = g.setDefaultBranch(project.ID, options.DefaultBranch)
	if err != nil {
		return 0, err
	}

	// Apply settings to all the branches interested
	requestsPayload := []gitlabSetupBranchRequest{
		defaultProjectDevelopSettings,
		defaultProjectStagingSettings,
		{
			Name:             options.DefaultBranch,
			PushAccessLevel:  0,
			MergeAccessLevel: 40,
		},
	}

	for _, payload := range requestsPayload {
		err = g.setupBranch(project.ID, payload)
		if err != nil {
			return 0, err
		}
	}

	// Set protected branches for tags
	err = g.setupTag(project.ID)
	if err != nil {
		return 0, err
	}

	// Apply the cleanUP policy for the project created
	err = g.applyCleanUpPolicy(project.ID)
	if err != nil {
		return 0, err
	}

	// If mirror is enables create the mirror project
	if options.Mirror {
		err = g.setupMirrorProject(options.Name, options.Path, g.mirror.GroupID)
		if err != nil {
			return 0, err
		}

		// Setup mirror project
		g.enableMirrorForProject(project.ID, options.Path)
	}

	// If requested, schedule the pipeline on the least used slot
	if options.Schedule {
		load, err := g.loadSchedules()
		if err != nil {
			return 0, err
		}

		description, err := g.createSchedule(project.ID, project.PathWithNamespace, options.DefaultBranch, load)
		if err != nil {
			return 0, fmt.Errorf("cannot create the schedule: %w", err)
		}

		ui.Success("Schedule created: %s", description)
	}

	return project.ID, nil
}

func (g *gitlab) CreateEnvs(projectID string, env string, envPath string) error {
	// Read the file env provided
	envFile, err := os.Open(envPath)
	if err != nil {
		return err
	}

	// Close the file once the function is finish
	defer envFile.Close()

	var failures []error
	created := 0

	// Create a scanner for read the file line by line
	scanner := bufio.NewScanner(envFile)
	scanner.Split(bufio.ScanLines)

	// Prepare two regexp for check the existence of env vars with some pattern.
	// If the var start with MASKED, on Gitlab the var must be set as "masked"
	// If the var start with NOPROTECTED, on Gitlab the var must be set as "no protected"
	maskedRgx := regexp.MustCompile(`MASKED_`)
	unprotectedRgx := regexp.MustCompile(`NOPROTECTED_`)

	// Read line by line the buffer
	for scanner.Scan() {
		// Take line into string rapresentation
		text := scanner.Text()

		// Each variable have this format. KEY = VALUE
		// Separate the key from value splitting on character "="
		// if the matchs are more than 2 means the value contains one
		// or more "=" characters. Join these arguments again.
		partials := strings.Split(text, "=")
		if len(partials) < 2 {
			continue
		} else if len(partials) > 2 {
			partials[1] = strings.Join(partials[1:], "=")
		}

		// Take the KEY value
		key := partials[0]

		// Take the VAlUE
		value := partials[1]

		// Check if the key is masked
		isMasked := maskedRgx.MatchString(key)

		// Check if the key is unprotected
		isUnProtected := unprotectedRgx.MatchString(key)

		// Remove the unprotected and masked prefix from the key
		key = maskedRgx.ReplaceAllString(key, "")
		key = unprotectedRgx.ReplaceAllString(key, "")

		// Create the payload for the env creation
		payload := gitlabCreateEnvRequest{
			VariableType:     "env_var",
			Key:              key,
			Value:            value,
			Masked:           isMasked,
			Protected:        !isUnProtected,
			EnvironmentScope: env,
		}

		// Create the environment variable
		_, err := g.request("POST", fmt.Sprintf("/projects/%s/variables", projectID), payload, nil)
		if err != nil {
			ui.Error("Error when creating %s: %v", key, err)
			failures = append(failures, fmt.Errorf("%s: %w", key, err))
			continue
		}
		created++
		ui.Success("Created %s", ui.Cyan(key))
	}

	ui.Blank()
	ui.Info("Created %d variables, %d failed", created, len(failures))

	return errors.Join(failures...)
}

func (g *gitlab) ListEnvs(projectID string, env string) error {
	// Take the list of env
	variables, err := g.listVariables(projectID, env)
	if err != nil {
		return err
	}

	// Group the variables found by environment
	var groupedVariables = map[string][]gitlabProjectListVariable{}
	var maxKeyLength = 0
	for _, variable := range variables {
		_, ok := groupedVariables[variable.EnvironmentScope]
		if !ok {
			groupedVariables[variable.EnvironmentScope] = []gitlabProjectListVariable{}
		}

		if len(variable.Key) > maxKeyLength {
			maxKeyLength = len(variable.Key) + 1
		}

		groupedVariables[variable.EnvironmentScope] = append(groupedVariables[variable.EnvironmentScope], variable)
	}

	for key, variables := range groupedVariables {
		ui.Section("# [%s]", key)
		for _, variable := range variables {
			keySpacer := make([]string, maxKeyLength-len(variable.Key))

			ui.Print("%s%s = %s", variable.Key, strings.Join(keySpacer, " "), variable.Value)
		}
	}

	return nil
}

func (g *gitlab) DeleteEnvs(projectID string, env string) error {
	variables, err := g.listVariables(projectID, env)
	if err != nil {
		return err
	}

	for _, variable := range variables {
		queryParams := map[string]string{}
		queryParams["filter[environment_scope]"] = variable.EnvironmentScope

		_, err = g.request("DELETE", fmt.Sprintf("/projects/%s/variables/%s", projectID, variable.Key), nil, queryParams)
		if err != nil {
			return err
		}
		ui.Success("Deleted %s", ui.Cyan(variable.Key))
	}

	ui.Blank()
	ui.Info("Deleted %d variables", len(variables))

	return nil
}

// The JSON round trip is what makes the two sides of the diff comparable
func desiredGroupSettings() (map[string]any, error) {
	asBytes, err := json.Marshal(defaultGroupSettings)
	if err != nil {
		return nil, err
	}

	var desired map[string]any
	err = json.Unmarshal(asBytes, &desired)

	return desired, err
}

// A missing value means the setting was never set, which for these booleans is false
func sameValue(current any, desired any) bool {
	if current == nil {
		return desired == false
	}

	return current == desired
}

func (g *gitlab) listGroups() ([]map[string]any, error) {
	var allGroups []map[string]any
	page := 1
	perPage := 100

	ui.Progress("Retrieving groups list...")

	for {
		endpoint := fmt.Sprintf("/groups?all_available=true&per_page=%d&page=%d", perPage, page)

		response, err := g.request("GET", endpoint, nil, nil)
		if err != nil {
			return nil, err
		}

		var groups []map[string]any
		if err := json.Unmarshal(response, &groups); err != nil {
			return nil, err
		}

		allGroups = append(allGroups, groups...)
		ui.Progress("Retrieving groups list... %d", len(allGroups))

		page++
		if len(groups) < perPage {
			break
		}
	}

	ui.Step("Retrieved %d groups", len(allGroups))

	return allGroups, nil
}

func groupIdentity(group map[string]any) (int, string) {
	id, _ := group["id"].(float64)
	fullPath, _ := group["full_path"].(string)

	return int(id), fullPath
}

func groupSettingsDiff(group map[string]any, desired map[string]any) (map[string]any, map[string]any) {
	changes := map[string]any{}
	from := map[string]any{}

	for key, value := range desired {
		if sameValue(group[key], value) {
			continue
		}

		changes[key] = value
		from[key] = currentValue(group[key], value)
	}

	return changes, from
}

// An unset boolean comes back as null but reads as false in the group UI
func currentValue(current any, desired any) any {
	if current == nil {
		if _, isBool := desired.(bool); isBool {
			return false
		}
	}

	return current
}

// Gitlab ignores unknown parameters on a PUT, so a mistyped json tag fails silently
func warnUnknownGroupSettings(group map[string]any, desired map[string]any) {
	for key := range desired {
		if _, isKnown := group[key]; !isKnown {
			ui.Warn("%s is not a known group attribute, Gitlab will ignore it", key)
		}
	}
}

func filterGroupHierarchy(groups []map[string]any, groupID int) []map[string]any {
	if groupID == 0 {
		return groups
	}

	root := ""
	for _, group := range groups {
		if id, fullPath := groupIdentity(group); id == groupID {
			root = fullPath
			break
		}
	}

	if root == "" {
		return nil
	}

	filtered := []map[string]any{}
	for _, group := range groups {
		_, fullPath := groupIdentity(group)
		if fullPath == root || strings.HasPrefix(fullPath, root+"/") {
			filtered = append(filtered, group)
		}
	}

	return filtered
}

func (g *gitlab) applyGroupSettings(groupID int, body any) error {
	_, err := g.request("PUT", fmt.Sprintf("/groups/%d", groupID), body, nil)

	return err
}

func isTopLevelGroup(group map[string]any) bool {
	return group["parent_id"] == nil
}

func (g *gitlab) listGroupLabels(groupID int) ([]gitlabLabelResponse, error) {
	var allLabels []gitlabLabelResponse
	perPage := 100

	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("/groups/%d/labels", groupID)
		response, err := g.request("GET", endpoint, nil, map[string]string{
			"include_ancestor_groups": "false",
			"per_page":                strconv.Itoa(perPage),
			"page":                    strconv.Itoa(page),
		})
		if err != nil {
			return nil, err
		}

		var labels []gitlabLabelResponse
		if err := json.Unmarshal(response, &labels); err != nil {
			return nil, err
		}

		allLabels = append(allLabels, labels...)
		if len(labels) < perPage {
			return allLabels, nil
		}
	}
}

// Labels the group has beyond the default ones are left alone
func groupLabelsDiff(current []gitlabLabelResponse, desired []groupLabel) []LabelDrift {
	byName := map[string]gitlabLabelResponse{}
	for _, label := range current {
		byName[label.Name] = label
	}

	drifts := []LabelDrift{}
	for _, label := range desired {
		existing, found := byName[label.Name]
		if !found {
			drifts = append(drifts, LabelDrift{Label: label})
			continue
		}

		if !strings.EqualFold(existing.Color, label.Color) || existing.Description != label.Description {
			drifts = append(drifts, LabelDrift{ID: existing.ID, Label: label})
		}
	}

	return drifts
}

func (g *gitlab) applyGroupLabels(groupID int, drifts []LabelDrift) error {
	for _, drift := range drifts {
		var err error
		if drift.ID == 0 {
			_, err = g.request("POST", fmt.Sprintf("/groups/%d/labels", groupID), drift.Label, nil)
		} else {
			_, err = g.request("PUT", fmt.Sprintf("/groups/%d/labels/%d", groupID, drift.ID), map[string]string{
				"color":       drift.Label.Color,
				"description": drift.Label.Description,
			}, nil)
		}

		if err != nil {
			return fmt.Errorf("label %s: %w", drift.Label.Name, err)
		}
	}

	return nil
}

// A groupID of zero means the whole instance
func (g *gitlab) GroupSettingsDrift(groupID int) ([]GroupDrift, error) {
	desired, err := desiredGroupSettings()
	if err != nil {
		return nil, err
	}

	groups, err := g.listGroups()
	if err != nil {
		return nil, err
	}

	if len(groups) > 0 {
		warnUnknownGroupSettings(groups[0], desired)
	}

	drifts := []GroupDrift{}
	for _, group := range filterGroupHierarchy(groups, groupID) {
		id, fullPath := groupIdentity(group)

		isExcluded, _ := g.contains(g.exclusions.GroupSettings, id)
		if isExcluded {
			continue
		}

		changes, from := groupSettingsDiff(group, desired)

		labels := []LabelDrift{}
		if isTopLevelGroup(group) {
			current, err := g.listGroupLabels(id)
			if err != nil {
				return nil, fmt.Errorf("labels of group %s: %w", fullPath, err)
			}
			labels = groupLabelsDiff(current, defaultGroupLabels)
		}

		if len(changes) == 0 && len(labels) == 0 {
			continue
		}

		drifts = append(drifts, GroupDrift{
			ID:       id,
			FullPath: fullPath,
			Changes:  changes,
			From:     from,
			Labels:   labels,
		})
	}

	return drifts, nil
}

func (g *gitlab) ApplyGroupSettings(drifts []GroupDrift, channel *chan string) error {
	wg := sync.WaitGroup{}
	var updated, failed atomic.Int32

	for _, drift := range drifts {
		wg.Add(1)
		go func(drift GroupDrift) {
			defer wg.Done()

			if len(drift.Changes) > 0 {
				err := g.applyGroupSettings(drift.ID, drift.Changes)
				if err != nil {
					failed.Add(1)
					*channel <- fmt.Sprintf("Error on update settings for group %s: %s", drift.FullPath, err.Error())
					return
				}
			}

			err := g.applyGroupLabels(drift.ID, drift.Labels)
			if err != nil {
				failed.Add(1)
				*channel <- fmt.Sprintf("Error on update labels for group %s: %s", drift.FullPath, err.Error())
				return
			}

			updated.Add(1)
			*channel <- fmt.Sprintf("Settings updated for group %s", drift.FullPath)
		}(drift)
	}

	wg.Wait()

	*channel <- ""
	*channel <- fmt.Sprintf("Updated %d of %d groups, %d failed", updated.Load(), len(drifts), failed.Load())

	return nil
}

// Create subgroup
func (g *gitlab) createGroup(payload gitlabCreateSubgroupRequest) (int, error) {
	// Check if name and path are property set
	if payload.Name == "" || payload.Path == "" {
		return 0, errors.New("missing name or path arguments")
	}

	// Execute the request
	bodyResponse, err := g.request("POST", "/groups", payload, nil)
	if err != nil {
		return 0, err
	}

	// Take the response
	var subgroup gitlabSubgroupResponse
	err = json.Unmarshal(bodyResponse, &subgroup)
	if err != nil {
		return 0, err
	}

	// POST /groups does not accept every managed setting
	err = g.applyGroupSettings(subgroup.ID, defaultGroupSettings)
	if err != nil {
		return 0, err
	}

	if payload.ParentID == nil {
		err = g.applyGroupLabels(subgroup.ID, groupLabelsDiff(nil, defaultGroupLabels))
		if err != nil {
			return 0, err
		}
	}

	// If the group is create at root level,
	// provide some default users to the group
	typeOfUsers := []gitlabDefaultUser{
		{tipology: gitlabDefaultGroupMemberDeveloper, permission: gitlabDeveloperPermission},
		{tipology: gitlabDefaultGroupMemberMaintainer, permission: gitlabMaintainerPermission},
		{tipology: gitlabDefaultGroupMemberOwner, permission: gitlabOwnerPermission},
		{tipology: gitlabDefaultGroupMember, permission: gitlabOwnerPermission},
	}

	for _, t := range typeOfUsers {
		defaultUsersOfType, err := g.listDefaultUsers(t.tipology)
		if err != nil {
			return 0, err
		}

		for _, user := range defaultUsersOfType {
			g.addUserToGroup(subgroup.ID, user.ID, t.permission)
		}
	}

	// Return the values
	return subgroup.ID, err
}

// Create group
func (g *gitlab) CreateGroup(name string, path string, visibility string) (int, error) {
	payload := gitlabCreateSubgroupRequest{
		Name:       name,
		Path:       path,
		ParentID:   nil,
		Visibility: visibility,
	}

	return g.createGroup(payload)
}

// Create subgroup
func (g *gitlab) CreateSubgroup(name string, path string, group *int) (int, error) {
	// Inherit some attributes from the parent group
	parentGroupDetail, err := g.viewGroup(*group)
	if err != nil {
		return 0, err
	}

	// Create the POST request payload
	payload := gitlabCreateSubgroupRequest{
		Name:       name,
		Path:       path,
		ParentID:   group,
		Visibility: parentGroupDetail.Visibility,
	}

	return g.createGroup(payload)
}

func (g *gitlab) BulkSettings(channel *chan string) error {
	projects, err := g.walkThroughRequest("/projects", []gitlabEntityWithID{}, 1)
	if err != nil {
		return err
	}

	wg := sync.WaitGroup{}

	for _, project := range projects {
		wg.Add(1)
		func(projectID int) {
			defer wg.Done()

			*channel <- fmt.Sprintf("Update project #%d settings", projectID)

			response, err := g.request("GET", fmt.Sprintf("/projects/%d/repository/branches", projectID), nil, nil)
			if err != nil {
				*channel <- fmt.Sprintf("error fetching branches for project #%d", projectID)
				return
			}

			var branches []gitlabBranchResponse

			err = json.Unmarshal(response, &branches)
			if err != nil {
				*channel <- fmt.Sprintf("cannot retrieve data about branches for project #%d", projectID)
				return
			}

			var branchAsOctet = 0
			defaultBranch := ""
			for _, branch := range branches {
				if branch.Default {
					branchAsOctet += 4
					defaultBranch = branch.Name
				}

				if branch.Name == "staging" {
					branchAsOctet += 2
				}

				if branch.Name == "develop" {
					branchAsOctet += 1
				}
			}

			var actions = []gitlabSetupBranchRequest{}

			// Project has only default branch like master or main
			if branchAsOctet == 4 {
				actions = append(actions, gitlabSetupBranchRequest{
					Name:             defaultBranch,
					PushAccessLevel:  30,
					MergeAccessLevel: 30,
				})
			}

			// Project has other branch before the default
			if branchAsOctet > 4 {
				actions = append(actions, gitlabSetupBranchRequest{
					Name:             defaultBranch,
					PushAccessLevel:  0,
					MergeAccessLevel: 40,
				})
			}

			// Project has only staging branch
			if branchAsOctet == 2 {
				actions = append(actions, gitlabSetupBranchRequest{
					Name:             "staging",
					PushAccessLevel:  30,
					MergeAccessLevel: 30,
				})
			}

			// Project has other branch before the staging
			if branchAsOctet == 3 || branchAsOctet == 6 || branchAsOctet == 7 {
				actions = append(actions, gitlabSetupBranchRequest{
					Name:             "staging",
					PushAccessLevel:  0,
					MergeAccessLevel: 30,
				})
			}

			// Project has develop branch
			if branchAsOctet == 1 || branchAsOctet == 3 || branchAsOctet == 5 || branchAsOctet == 7 {
				actions = append(actions, gitlabSetupBranchRequest{
					Name:             "develop",
					PushAccessLevel:  30,
					MergeAccessLevel: 30,
				})
			}

			switch branchAsOctet {
			case 7, 5, 4:
				err = g.setDefaultBranch(projectID, defaultBranch)
				if err != nil {
					*channel <- fmt.Sprintf(messageErrorSetDefaultBranch, defaultBranch, projectID, err.Error())
				} else {
					*channel <- fmt.Sprintf(messageSetDefaultBranch, defaultBranch, projectID)
				}
			case 6, 3:
				err = g.setDefaultBranch(projectID, "staging")
				if err != nil {
					*channel <- fmt.Sprintf(messageErrorSetDefaultBranch, "staging", projectID, err.Error())
				} else {
					*channel <- fmt.Sprintf(messageSetDefaultBranch, "staging", projectID)
				}
			case 1:
				err = g.setDefaultBranch(projectID, "develop")
				if err != nil {
					*channel <- fmt.Sprintf(messageErrorSetDefaultBranch, "develop", projectID, err.Error())
				} else {
					*channel <- fmt.Sprintf(messageSetDefaultBranch, "develop", projectID)
				}
			}

			// Setup branches
			for _, action := range actions {
				err = g.reSetupBranch(projectID, action)
				if err != nil {
					*channel <- fmt.Sprintf("Error on setup branch for project #%d: %s", projectID, err.Error())
				}
			}

			// Apply cleanup policy
			err = g.applyCleanUpPolicy(projectID)
			if err != nil {
				*channel <- fmt.Sprintf("Error on apply cleanup policy for project #%d: %s", projectID, err.Error())
			}

		}(project.ID)
	}

	wg.Wait()

	*channel <- ""
	*channel <- fmt.Sprintf("Processed %d projects", len(projects))

	return nil
}

// findUser looks for a user by username or, when the value contains an @,
// by email. It fails if no user matches exactly.
func (g *gitlab) findUser(usernameOrEmail string) (gitlabUser, error) {
	filters := map[string]string{"username": usernameOrEmail}
	byEmail := strings.Contains(usernameOrEmail, "@")
	if byEmail {
		filters = map[string]string{"search": usernameOrEmail}
	}

	users, err := g.listUsers(filters)
	if err != nil {
		return gitlabUser{}, err
	}

	for _, user := range users {
		if !byEmail || strings.EqualFold(user.Email, usernameOrEmail) {
			return user, nil
		}
	}

	return gitlabUser{}, fmt.Errorf("user %q does not exist on gitlab (searched by %s)", usernameOrEmail, map[bool]string{true: "email", false: "username"}[byEmail])
}

// deprovisioningConcurrency caps the parallel DELETE requests, to stay
// well below the GitLab rate limit.
const deprovisioningConcurrency = 5

// listUserMemberships returns every group and project the user is member of.
func (g *gitlab) listUserMemberships(userID int) ([]gitlabMembership, error) {
	memberships := []gitlabMembership{}

	for page := 1; ; page++ {
		response, err := g.request("GET", fmt.Sprintf("/users/%d/memberships", userID), nil, map[string]string{
			"page":     strconv.Itoa(page),
			"per_page": "100",
		})
		if err != nil {
			ui.EndProgress()
			return nil, err
		}

		var list []gitlabMembership
		if err := json.Unmarshal(response, &list); err != nil {
			ui.EndProgress()
			return nil, err
		}

		if len(list) == 0 {
			ui.Step("Retrieved %d memberships", len(memberships))
			return memberships, nil
		}

		memberships = append(memberships, list...)
		ui.Progress("Retrieving memberships... %d", len(memberships))
	}
}

// isNotFound tells if a request failed because the entity does not exist
// (helpers.Request returns the body of the response as error).
func isNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "404")
}

// Handle deprovisioninig of a user: remove it from every group and project.
// With dryRun it only lists the memberships that would be removed.
func (g *gitlab) Deprovisioning(username string, dryRun bool) error {
	// Retrieve the user by the username (or the email) provided.
	user, err := g.findUser(username)
	if err != nil {
		return err
	}
	userID := user.ID

	memberships, err := g.listUserMemberships(userID)
	if err != nil {
		return err
	}

	if len(memberships) == 0 {
		ui.Info("User %q is not member of any group or project", username)
		return nil
	}

	if dryRun {
		ui.Info("Dry run, %q would be removed from:", username)
		rows := [][]string{}
		for _, m := range memberships {
			rows = append(rows, []string{ui.Dim(strings.ToLower(m.SourceType)), ui.Cyan(m.SourceName)})
		}
		ui.Table(rows)
		ui.Blank()
		ui.Info("%d memberships would be removed", len(memberships))
		return nil
	}

	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		failures []error
		groups   int
		projects int
		done     int
	)
	slots := make(chan struct{}, deprovisioningConcurrency)

	for _, membership := range memberships {
		wg.Add(1)
		slots <- struct{}{}
		go func(m gitlabMembership) {
			defer wg.Done()
			defer func() { <-slots }()

			kind := "groups"
			if m.SourceType == "Project" {
				kind = "projects"
			}

			_, err := g.request("DELETE", fmt.Sprintf("/%s/%d/members/%d", kind, m.SourceID, userID), nil, nil)

			mu.Lock()
			defer mu.Unlock()
			done++
			ui.Progress("Removing memberships... %d/%d", done, len(memberships))

			switch {
			// Access inherited from a parent group: nothing to remove here.
			case isNotFound(err):
			case err != nil:
				failures = append(failures, fmt.Errorf("%s %s: %w", strings.TrimSuffix(kind, "s"), m.SourceName, err))
			case kind == "groups":
				groups++
			default:
				projects++
			}
		}(membership)
	}

	wg.Wait()
	ui.EndProgress()

	ui.Success("Removed %q from %d groups and %d projects", username, groups, projects)

	return errors.Join(failures...)
}

// listGroupAccessTokens returns the access tokens of a group, revoked ones excluded.
func (g *gitlab) listGroupAccessTokens(groupID int) ([]gitlabAccessToken, error) {
	tokens := []gitlabAccessToken{}

	for page := 1; ; page++ {
		response, err := g.request("GET", fmt.Sprintf("/groups/%d/access_tokens", groupID), nil, map[string]string{
			"page":     strconv.Itoa(page),
			"per_page": "100",
		})
		if err != nil {
			return nil, err
		}

		var list []gitlabAccessToken
		if err := json.Unmarshal(response, &list); err != nil {
			return nil, err
		}

		for _, token := range list {
			if !token.Revoked {
				tokens = append(tokens, token)
			}
		}

		if len(list) < 100 {
			return tokens, nil
		}
	}
}

// tokenExpiration describes when a token expires and tells if it matches the
// "expiring within N days" filter (expired tokens always match).
func tokenExpiration(token gitlabAccessToken, now time.Time, expiringDays int) (string, bool) {
	if token.ExpiresAt == "" {
		return "never expires", expiringDays < 0
	}

	expiresAt, err := time.Parse("2006-01-02", token.ExpiresAt)
	if err != nil {
		return "expires " + token.ExpiresAt, expiringDays < 0
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	days := int(expiresAt.Sub(today).Hours() / 24)

	switch {
	case days < 0:
		return fmt.Sprintf("EXPIRED on %s (%d days ago)", token.ExpiresAt, -days), true
	case days == 0:
		return fmt.Sprintf("expires today (%s)", token.ExpiresAt), true
	default:
		return fmt.Sprintf("expires %s (in %d days)", token.ExpiresAt, days), expiringDays < 0 || days <= expiringDays
	}
}

// ListGroupAccessTokens prints the access tokens of every group. With
// expiringDays >= 0 only the expired ones and the ones expiring within that
// number of days are shown.
func (g *gitlab) ListGroupAccessTokens(expiringDays int) error {
	groups, err := g.listGroups()
	if err != nil {
		return err
	}

	type result struct {
		tokens  []gitlabAccessToken
		skipped error
	}
	results := make([]result, len(groups))

	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		done int
	)
	slots := make(chan struct{}, deprovisioningConcurrency)

	for i, group := range groups {
		id, _ := groupIdentity(group)
		wg.Add(1)
		slots <- struct{}{}
		go func(i, id int) {
			defer wg.Done()
			defer func() { <-slots }()

			tokens, err := g.listGroupAccessTokens(id)

			mu.Lock()
			defer mu.Unlock()
			results[i] = result{tokens: tokens, skipped: err}
			done++
			ui.Progress("Checking group access tokens... %d/%d", done, len(groups))
		}(i, id)
	}

	wg.Wait()
	ui.Step("Checked the access tokens of %d groups", len(groups))

	now := time.Now()
	tokensShown, groupsShown := 0, 0
	skipped := []string{}

	for i, group := range groups {
		_, fullPath := groupIdentity(group)
		webURL, _ := group["web_url"].(string)

		if results[i].skipped != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %s", fullPath, strings.TrimSpace(results[i].skipped.Error())))
			continue
		}

		rows := [][]string{}
		for _, token := range results[i].tokens {
			expiration, show := tokenExpiration(token, now, expiringDays)
			if !show {
				continue
			}
			switch {
			case strings.HasPrefix(expiration, "EXPIRED"):
				expiration = ui.Red(expiration)
			case strings.HasPrefix(expiration, "expires today"):
				expiration = ui.Yellow(expiration)
			}
			rows = append(rows, []string{ui.Cyan(token.Name), ui.Dim(strings.Join(token.Scopes, ", ")), expiration})
		}

		if len(rows) == 0 {
			continue
		}

		groupsShown++
		tokensShown += len(rows)
		ui.Section("%s %s", ui.Cyan(fullPath), ui.Dim("("+webURL+")"))
		ui.Table(rows)
	}

	ui.Blank()
	ui.Info("Found %d tokens in %d groups", tokensShown, groupsShown)

	if len(skipped) > 0 {
		ui.Warn("Skipped %d groups (no permission or error):", len(skipped))
		for _, s := range skipped {
			ui.Item("%s", s)
		}
	}

	return nil
}

func NewGitlab(apiURL string, token string, mirror GitlabMirrorOptions, exclusions GitlabExclusionsConfig) Gitlab {
	return &gitlab{
		apiURL:     apiURL,
		token:      token,
		mirror:     mirror,
		exclusions: exclusions,
	}
}
