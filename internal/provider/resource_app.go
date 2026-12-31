package provider

import (
	"context"
	"reflect"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/resourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/tebibcloud/terraform-provider-tebibcloud/internal/client"
)

// -- tebibcloud_app (ADR 0058) -------------------------------------------------------------------

type appResource struct{ base }

type appModel struct {
	projectMeta
	Region               types.String   `tfsdk:"region"`
	Zone                 types.String   `tfsdk:"zone"`
	VPCID                types.String   `tfsdk:"vpc_id"`
	SubnetID             types.String   `tfsdk:"subnet_id"`
	Image                types.String   `tfsdk:"image"`
	RegistryCredentialID types.String   `tfsdk:"registry_credential_id"`
	GithubRepo           types.String   `tfsdk:"github_repo"`
	GithubBranch         types.String   `tfsdk:"github_branch"`
	GithubRootDir        types.String   `tfsdk:"github_root_dir"`
	AutoDeploy           types.Bool     `tfsdk:"auto_deploy"`
	Web                  types.Object   `tfsdk:"web"`
	Worker               types.Object   `tfsdk:"worker"`
	Cron                 types.Object   `tfsdk:"cron"`
	Env                  types.Map      `tfsdk:"env"`
	URL                  types.String   `tfsdk:"url"`
	Hostname             types.String   `tfsdk:"hostname"`
	DatabaseID           types.String   `tfsdk:"database_id"`
	Release              types.Int64    `tfsdk:"release"`
	Timeouts             timeouts.Value `tfsdk:"timeouts"`
}

// appProcessModel is one process (web, worker or cron) in the configuration.
type appProcessModel struct {
	Size              types.String `tfsdk:"size"`
	Replicas          types.Int64  `tfsdk:"replicas"`
	Autoscale         types.Bool   `tfsdk:"autoscale"`
	MinReplicas       types.Int64  `tfsdk:"min_replicas"`
	MaxReplicas       types.Int64  `tfsdk:"max_replicas"`
	AutoscaleMetric   types.String `tfsdk:"autoscale_metric"`
	AutoscaleTarget   types.Int64  `tfsdk:"autoscale_target"`
	Command           types.List   `tfsdk:"command"`
	Port              types.Int64  `tfsdk:"port"`
	HealthPath        types.String `tfsdk:"health_path"`
	Schedule          types.String `tfsdk:"schedule"`
	ConcurrencyPolicy types.String `tfsdk:"concurrency_policy"`
	TimeoutSeconds    types.Int64  `tfsdk:"timeout_seconds"`
}

var appProcessAttrTypes = map[string]attr.Type{
	"size": types.StringType, "replicas": types.Int64Type, "autoscale": types.BoolType,
	"min_replicas": types.Int64Type, "max_replicas": types.Int64Type,
	"autoscale_metric": types.StringType, "autoscale_target": types.Int64Type,
	"command": types.ListType{ElemType: types.StringType}, "port": types.Int64Type,
	"health_path": types.StringType, "schedule": types.StringType,
	"concurrency_policy": types.StringType, "timeout_seconds": types.Int64Type,
}

func processAttr(kind, desc string) schema.SingleNestedAttribute {
	optInt := func(d string, v ...validator.Int64) schema.Int64Attribute {
		return schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: d, Validators: v,
			PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}}
	}
	optStr := func(d string, v ...validator.String) schema.StringAttribute {
		return schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: d, Validators: v,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}}
	}
	attrs := map[string]schema.Attribute{
		"size": optStr("Size: `xs`, `s`, `m` or `l`.", stringvalidator.OneOf("xs", "s", "m", "l")),
		// replicas has no UseStateForUnknown: the platform may move it when autoscaling is switched.
		"replicas": schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: "Fixed number of replicas, 1-20.",
			Validators: []validator.Int64{int64validator.Between(1, 20)}},
		"autoscale": schema.BoolAttribute{Optional: true, Computed: true,
			MarkdownDescription: "Scale between `min_replicas` and `max_replicas` instead of keeping `replicas`.",
			PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()}},
		"min_replicas":     optInt("Fewest replicas when autoscaling, 1-20.", int64validator.Between(1, 20)),
		"max_replicas":     optInt("Most replicas when autoscaling, 1-20.", int64validator.Between(1, 20)),
		"autoscale_metric": optStr("`cpu` or `memory`.", stringvalidator.OneOf("cpu", "memory")),
		"autoscale_target": optInt("Target percent of the request, 10-95.", int64validator.Between(10, 95)),
		"command": schema.ListAttribute{Optional: true, Computed: true, ElementType: types.StringType,
			MarkdownDescription: "Replaces the image's command, one word per element.",
			PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()}},
		"port":               optInt("web only: the port the process listens on."),
		"health_path":        optStr("web only: the path probed for health."),
		"schedule":           optStr("cron only: five fields (UTC), e.g. `*/15 * * * *`."),
		"concurrency_policy": optStr("cron only: `forbid` (default) skips a run while the last is going, `replace` stops it.", stringvalidator.OneOf("forbid", "replace")),
		"timeout_seconds":    optInt("cron only: a run is stopped after this long."),
	}
	return schema.SingleNestedAttribute{
		Optional: true, Computed: kind == "web", MarkdownDescription: desc, Attributes: attrs,
		PlanModifiers: processPlanModifiers(kind),
	}
}

func processPlanModifiers(kind string) []planmodifier.Object {
	if kind == "web" {
		return []planmodifier.Object{objectplanmodifier.UseStateForUnknown()}
	}
	return nil
}

func newAppResource() resource.Resource { return &appResource{} }

func (r *appResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_app"
}

func (r *appResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	return []resource.ConfigValidator{
		resourcevalidator.ExactlyOneOf(path.MatchRoot("image"), path.MatchRoot("github_repo")),
	}
}

func (r *appResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An app: a web service with optional workers and scheduled jobs, run from a " +
			"container image (`image`) or built from a GitHub repository (`github_repo`). Environment " +
			"variables (`env`) are sensitive and write-only: the API never returns their values, so a " +
			"variable changed outside Terraform is not detected (one removed is). Changing `env`, a " +
			"process or `image` makes a new release. Attach a database with " +
			"`tebibcloud_app_database_attachment` and serve it on your own name with `tebibcloud_app_domain`.",
		Attributes: mergeAttrs(metaAttrs("apps", "App ID."), map[string]schema.Attribute{
			"image": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "A container image, e.g. `nginx:1.27` or `ghcr.io/org/app@sha256:...`. " +
					"Changing it deploys the new image. Set this or `github_repo`.",
			},
			"registry_credential_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "ID of a saved registry credential, for a private image.",
			},
			"github_repo": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "`owner/name` of a repository the installed GitHub App can read. " +
					"Changing it replaces the app. Set this or `image`.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"github_branch": schema.StringAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "The branch to build and deploy (default `main`). Takes effect on the next build.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"github_root_dir": schema.StringAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "A folder inside the repository (default: the root).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"auto_deploy": schema.BoolAttribute{
				Optional: true, Computed: true,
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
				MarkdownDescription: "Build and deploy on every push to the branch (default `true`).",
			},
			"web":    processAttr("web", "The web process, reached at the app's URL."),
			"worker": processAttr("worker", "A background process with no address."),
			"cron":   processAttr("cron", "A scheduled process. Needs `schedule`."),
			"env": schema.MapAttribute{
				Optional: true, Sensitive: true, ElementType: types.StringType,
				MarkdownDescription: "Environment variables. Sensitive: kept in the Terraform state, so keep the state encrypted.",
			},
			"region": regionAttr("the home region"),
			"zone":   zoneAttr(),
			"vpc_id": schema.StringAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "VPC ID (`vpc-...`) the app's pods sit in. Default: the subnet's VPC, else the project's default VPC. " +
					"Changing it replaces the app.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown(),
				},
			},
			"subnet_id": schema.StringAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "Subnet ID (`subnet-...`) the app's pods sit on. Default: the VPC's default subnet. " +
					"VMs and load balancers of the VPC reach the app; its internet access goes through the VPC's NAT gateway " +
					"(without one the app has no internet). Changing it replaces the app.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown(),
				},
			},
			"url":         volatileString("The app's address."),
			"hostname":    computedString("The app's host name."),
			"database_id": volatileString("The managed Postgres attached to the app (see `tebibcloud_app_database_attachment`)."),
			"release":     volatileInt("The number of the newest release. A new image, environment or process makes a new one."),
		}),
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

// ModifyPlan keeps the release number when nothing that makes a release changes (a description or
// a tag, say), so the plan does not show it as "known after apply" and the number stays put.
// An app that is not active yet may still get its first release while the update waits.
func (r *appResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	// A replacement makes a new app: its first release is not the old one's number.
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() || len(resp.RequiresReplace) > 0 {
		return
	}
	var plan, state appModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if isActive(state.State) && plan.Env.Equal(state.Env) && plan.Image.Equal(state.Image) &&
		plan.RegistryCredentialID.Equal(state.RegistryCredentialID) &&
		plan.Web.Equal(state.Web) && plan.Worker.Equal(state.Worker) && plan.Cron.Equal(state.Cron) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("release"), state.Release)...)
	}
}

func (r *appResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (r *appResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importProjectScoped(ctx, req, resp)
}

func appPath(project, id string) string { return client.ProjectPath(project, "apps", id) }

func processToObject(p *client.AppProcess) types.Object {
	if p == nil {
		return types.ObjectNull(appProcessAttrTypes)
	}
	return types.ObjectValueMust(appProcessAttrTypes, map[string]attr.Value{
		"size": types.StringValue(p.Size), "replicas": types.Int64Value(p.Replicas),
		"autoscale": types.BoolValue(p.Autoscale), "min_replicas": types.Int64Value(p.MinReplicas),
		"max_replicas": types.Int64Value(p.MaxReplicas), "autoscale_metric": types.StringValue(p.AutoscaleMetric),
		"autoscale_target": types.Int64Value(p.AutoscaleTarget), "command": stringListValue(p.Command),
		"port": optInt(p.Port), "health_path": optString(p.HealthPath), "schedule": optString(p.Schedule),
		"concurrency_policy": optString(p.ConcurrencyPolicy), "timeout_seconds": optInt(p.TimeoutSeconds),
	})
}

func (m *appModel) fromAPI(a *client.App) {
	m.projectMeta.fromAPI(a.Meta)
	m.Region = types.StringValue(a.Region)
	m.Zone = zoneValue(a.Zone)
	m.VPCID = types.StringValue(a.VPCID)
	m.SubnetID = types.StringValue(a.SubnetID)
	if a.Source == "github" {
		m.Image = types.StringNull()
		m.GithubRepo = types.StringValue(a.GithubRepo)
	} else {
		m.Image = types.StringValue(a.Image)
		m.GithubRepo = types.StringNull()
	}
	m.RegistryCredentialID = optString(a.RegistryCredentialID)
	m.GithubBranch = types.StringValue(a.GithubBranch)
	m.GithubRootDir = types.StringValue(a.RootDir)
	m.AutoDeploy = types.BoolValue(a.AutoDeploy)
	m.Web = processToObject(a.Process("web"))
	m.Worker = processToObject(a.Process("worker"))
	m.Cron = processToObject(a.Process("cron"))
	m.URL = types.StringValue(a.URL)
	m.Hostname = types.StringValue(a.Hostname)
	m.DatabaseID = optString(a.DatabaseID)
	if a.Release != nil {
		m.Release = types.Int64Value(a.Release.Number)
	} else {
		m.Release = types.Int64Null()
	}
	// The API returns variable names only: keep the values we know for the names still set.
	if !m.Env.IsNull() && !m.Env.IsUnknown() {
		have := map[string]bool{}
		for _, k := range a.EnvKeys {
			have[k] = true
		}
		kept := map[string]attr.Value{}
		for k, v := range m.Env.Elements() {
			if have[k] {
				kept[k] = v
			}
		}
		m.Env = types.MapValueMust(types.StringType, kept)
	}
}

// processIn is the request for a process: every configured value (create) or only the values that
// changed against prior (an update). A null prior sends everything configured.
func processIn(ctx context.Context, plan, prior types.Object, diags *diag.Diagnostics) *client.AppProcessIn {
	if plan.IsNull() || plan.IsUnknown() {
		return nil
	}
	var p, s appProcessModel
	diags.Append(plan.As(ctx, &p, basetypes.ObjectAsOptions{})...)
	if !prior.IsNull() && !prior.IsUnknown() {
		diags.Append(prior.As(ctx, &s, basetypes.ObjectAsOptions{})...)
	} else {
		s = appProcessModel{
			Size: types.StringNull(), Replicas: types.Int64Null(), Autoscale: types.BoolNull(),
			MinReplicas: types.Int64Null(), MaxReplicas: types.Int64Null(), AutoscaleMetric: types.StringNull(),
			AutoscaleTarget: types.Int64Null(), Command: types.ListNull(types.StringType), Port: types.Int64Null(),
			HealthPath: types.StringNull(), Schedule: types.StringNull(), ConcurrencyPolicy: types.StringNull(),
			TimeoutSeconds: types.Int64Null(),
		}
	}
	out := &client.AppProcessIn{}
	str := func(v, old types.String) *string {
		if v.IsNull() || v.IsUnknown() || v.Equal(old) {
			return nil
		}
		return ptr(v.ValueString())
	}
	num := func(v, old types.Int64) *int64 {
		if v.IsNull() || v.IsUnknown() || v.Equal(old) {
			return nil
		}
		return ptr(v.ValueInt64())
	}
	out.Size, out.Schedule = str(p.Size, s.Size), str(p.Schedule, s.Schedule)
	out.AutoscaleMetric, out.HealthPath = str(p.AutoscaleMetric, s.AutoscaleMetric), str(p.HealthPath, s.HealthPath)
	out.ConcurrencyPolicy = str(p.ConcurrencyPolicy, s.ConcurrencyPolicy)
	out.Replicas, out.MinReplicas, out.MaxReplicas = num(p.Replicas, s.Replicas), num(p.MinReplicas, s.MinReplicas), num(p.MaxReplicas, s.MaxReplicas)
	out.AutoscaleTarget, out.Port, out.TimeoutSeconds = num(p.AutoscaleTarget, s.AutoscaleTarget), num(p.Port, s.Port), num(p.TimeoutSeconds, s.TimeoutSeconds)
	if !p.Autoscale.IsNull() && !p.Autoscale.IsUnknown() && !p.Autoscale.Equal(s.Autoscale) {
		out.Autoscale = ptr(p.Autoscale.ValueBool())
	}
	if !p.Command.IsNull() && !p.Command.IsUnknown() && !p.Command.Equal(s.Command) {
		out.Command = stringsFromList(ctx, p.Command, diags)
	}
	return out
}

func (r *appResource) settled(ctx context.Context, project, id string) (*client.App, error) {
	return client.Wait[client.App](ctx, r.client(), appPath(project, id), nil)
}

func (r *appResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan appModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(plan.ProjectID, &resp.Diagnostics)
	d, ds := plan.Timeouts.Create(ctx, 30*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	body := client.AppIn{
		Name: plan.Name.ValueString(), Description: plan.Description.ValueString(),
		Tags: tagsFrom(ctx, plan.Tags, &resp.Diagnostics), Region: strPtr(plan.Region), Zone: strPtr(plan.Zone),
		VPCID: strPtr(plan.VPCID), SubnetID: strPtr(plan.SubnetID),
		Image: strPtr(plan.Image), RegistryCredentialID: strPtr(plan.RegistryCredentialID),
		Web:    processIn(ctx, plan.Web, types.ObjectNull(appProcessAttrTypes), &resp.Diagnostics),
		Worker: processIn(ctx, plan.Worker, types.ObjectNull(appProcessAttrTypes), &resp.Diagnostics),
		Cron:   processIn(ctx, plan.Cron, types.ObjectNull(appProcessAttrTypes), &resp.Diagnostics),
	}
	if repo := strPtr(plan.GithubRepo); repo != nil {
		body.Github = &client.AppGithubIn{Repo: *repo, Branch: "main", AutoDeploy: true}
		if b := strPtr(plan.GithubBranch); b != nil {
			body.Github.Branch = *b
		}
		body.Github.RootDir = plan.GithubRootDir.ValueString()
		if !plan.AutoDeploy.IsNull() && !plan.AutoDeploy.IsUnknown() {
			body.Github.AutoDeploy = plan.AutoDeploy.ValueBool()
		}
	}
	if !plan.Env.IsNull() && !plan.Env.IsUnknown() {
		resp.Diagnostics.Append(plan.Env.ElementsAs(ctx, &body.Env, false)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	var created client.App
	// Not retried: a replayed create would answer that the name is taken.
	if err := r.client().Post(ctx, client.ProjectPath(project, "apps"), body, &created); err != nil {
		apiError(&resp.Diagnostics, "Creating the app", err)
		return
	}
	plan.fromAPI(&created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	settled, err := client.WaitCreated[client.App](ctx, r.client(), appPath(project, created.ID), nil)
	if settled != nil {
		plan.fromAPI(settled)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	if err != nil {
		createWaitError(&resp.Diagnostics, "the app", err)
	}
}

func (r *appResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state appModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(state.ProjectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	var got client.App
	err := r.client().Get(ctx, appPath(project, state.ID.ValueString()), &got)
	if client.IsNotFound(err) || (err == nil && got.State == "deleted") {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		apiError(&resp.Diagnostics, "Reading the app", err)
		return
	}
	state.fromAPI(&got)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *appResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state appModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := plan.Timeouts.Update(ctx, 30*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	project, id := state.ProjectID.ValueString(), state.ID.ValueString()
	c := r.client()
	base := appPath(project, id)

	var patch client.AppPatch
	changed := false
	if tp := tagsPatch(ctx, plan.projectMeta, state.projectMeta, &resp.Diagnostics); tp != nil {
		patch.Description, patch.Tags = tp.Description, tp.Tags
		changed = true
	}
	var gh client.AppGithubPatch
	ghChanged := false
	if !plan.GithubBranch.IsUnknown() && !plan.GithubBranch.Equal(state.GithubBranch) {
		gh.Branch, ghChanged = ptr(plan.GithubBranch.ValueString()), true
	}
	if !plan.GithubRootDir.IsUnknown() && !plan.GithubRootDir.Equal(state.GithubRootDir) {
		gh.RootDir, ghChanged = ptr(plan.GithubRootDir.ValueString()), true
	}
	if !plan.AutoDeploy.IsUnknown() && !plan.AutoDeploy.Equal(state.AutoDeploy) {
		gh.AutoDeploy, ghChanged = ptr(plan.AutoDeploy.ValueBool()), true
	}
	if ghChanged {
		patch.Github, changed = &gh, true
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if changed {
		if err := c.Patch(ctx, base, patch, nil); err != nil {
			apiError(&resp.Diagnostics, "Updating the app", err)
			return
		}
	}

	// Environment: set what is new or different, unset what is gone.
	if !plan.Env.Equal(state.Env) {
		var want, had map[string]string
		if !plan.Env.IsNull() && !plan.Env.IsUnknown() {
			resp.Diagnostics.Append(plan.Env.ElementsAs(ctx, &want, false)...)
		}
		if !state.Env.IsNull() && !state.Env.IsUnknown() {
			resp.Diagnostics.Append(state.Env.ElementsAs(ctx, &had, false)...)
		}
		body := client.AppEnvIn{Set: map[string]string{}}
		for k, v := range want {
			if old, ok := had[k]; !ok || old != v {
				body.Set[k] = v
			}
		}
		for k := range had {
			if _, ok := want[k]; !ok {
				body.Unset = append(body.Unset, k)
			}
		}
		if resp.Diagnostics.HasError() {
			return
		}
		if len(body.Set) > 0 || len(body.Unset) > 0 {
			if err := c.Patch(ctx, base+"/env", body, nil); err != nil {
				apiError(&resp.Diagnostics, "Changing the app's environment", err)
				return
			}
		}
	}

	// Processes: add, change or remove each of web, worker and cron.
	for _, p := range []struct {
		kind        string
		plan, state types.Object
	}{{"web", plan.Web, state.Web}, {"worker", plan.Worker, state.Worker}, {"cron", plan.Cron, state.Cron}} {
		endpoint := base + "/processes/" + p.kind
		switch {
		case p.plan.IsUnknown() || p.plan.Equal(p.state):
			continue
		case p.plan.IsNull():
			if p.state.IsNull() || p.kind == "web" {
				continue
			}
			if err := c.Delete(ctx, endpoint, nil); err != nil && !client.IsNotFound(err) {
				apiError(&resp.Diagnostics, "Removing the "+p.kind+" process", err)
				return
			}
		case p.state.IsNull():
			body := processIn(ctx, p.plan, p.state, &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}
			if err := c.Put(ctx, endpoint, body, nil); err != nil {
				apiError(&resp.Diagnostics, "Adding the "+p.kind+" process", err)
				return
			}
		default:
			body := processIn(ctx, p.plan, p.state, &resp.Diagnostics)
			if resp.Diagnostics.HasError() {
				return
			}
			if body == nil || reflect.DeepEqual(*body, client.AppProcessIn{}) {
				continue // nothing the API holds changed: no call, no new release
			}
			if err := c.Patch(ctx, endpoint, body, nil); err != nil {
				apiError(&resp.Diagnostics, "Changing the "+p.kind+" process", err)
				return
			}
		}
	}

	// A new image, or another registry credential, is a deployment.
	if !plan.Image.IsNull() && (!plan.Image.Equal(state.Image) || !plan.RegistryCredentialID.Equal(state.RegistryCredentialID)) {
		body := client.AppDeploymentIn{Image: strPtr(plan.Image), RegistryCredentialID: strPtr(plan.RegistryCredentialID)}
		if err := c.Post(ctx, base+"/deployments", body, nil); err != nil {
			apiError(&resp.Diagnostics, "Deploying the app", err)
			return
		}
	}

	settled, err := r.settled(ctx, project, id)
	if err != nil {
		waitError(&resp.Diagnostics, "the app", err)
		return
	}
	plan.fromAPI(settled)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *appResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state appModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 30*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	if err := deleteAndWait[client.App](ctx, r.client(), appPath(state.ProjectID.ValueString(), state.ID.ValueString())); err != nil {
		apiError(&resp.Diagnostics, "Deleting the app", err)
	}
}
