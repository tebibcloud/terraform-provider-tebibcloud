package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/tebibcloud/terraform-provider-tebibcloud/internal/client"
)

// -- tebibcloud_app (data source) ----------------------------------------------------------------

type appDataSource struct{ base }

type appDataModel struct {
	ProjectID     types.String `tfsdk:"project_id"`
	ID            types.String `tfsdk:"id"`
	Name          types.String `tfsdk:"name"`
	TRN           types.String `tfsdk:"trn"`
	Description   types.String `tfsdk:"description"`
	Tags          types.Map    `tfsdk:"tags"`
	State         types.String `tfsdk:"state"`
	Region        types.String `tfsdk:"region"`
	Zone          types.String `tfsdk:"zone"`
	VPCID         types.String `tfsdk:"vpc_id"`
	SubnetID      types.String `tfsdk:"subnet_id"`
	Source        types.String `tfsdk:"source"`
	Image         types.String `tfsdk:"image"`
	GithubRepo    types.String `tfsdk:"github_repo"`
	GithubBranch  types.String `tfsdk:"github_branch"`
	GithubRootDir types.String `tfsdk:"github_root_dir"`
	AutoDeploy    types.Bool   `tfsdk:"auto_deploy"`
	URL           types.String `tfsdk:"url"`
	Hostname      types.String `tfsdk:"hostname"`
	DatabaseID    types.String `tfsdk:"database_id"`
	Release       types.Int64  `tfsdk:"release"`
	EnvKeys       types.List   `tfsdk:"env_keys"`
	Domains       types.List   `tfsdk:"domains"`
	Processes     types.List   `tfsdk:"processes"`
}

var appDataProcessAttrTypes = map[string]attr.Type{
	"type": types.StringType, "size": types.StringType, "replicas": types.Int64Type,
	"autoscale": types.BoolType, "min_replicas": types.Int64Type, "max_replicas": types.Int64Type,
	"command": types.ListType{ElemType: types.StringType}, "port": types.Int64Type, "schedule": types.StringType,
}

func newAppDataSource() datasource.DataSource { return &appDataSource{} }

func (d *appDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_app"
}

func (d *appDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := lookupAttrs("app")
	delete(attrs, "default") // a project has no default app
	resp.Schema = schema.Schema{
		MarkdownDescription: "Looks up an app by ID or by name. Environment variable values are never " +
			"returned, only their names.",
		Attributes: mergeDS(attrs, map[string]schema.Attribute{
			"region":          dsString("Region code, e.g. `neo`."),
			"zone":            dsString("Zone code in the region, empty if the platform didn't pick one."),
			"vpc_id":          dsString("The VPC the app's pods sit in."),
			"subnet_id":       dsString("The subnet of that VPC the pods sit on."),
			"source":          dsString("`image` or `github`."),
			"image":           dsString("The image the app runs (for a GitHub app, the one built last)."),
			"github_repo":     dsString("The repository, `owner/name`, for a GitHub app."),
			"github_branch":   dsString("The branch that is built."),
			"github_root_dir": dsString("The folder inside the repository."),
			"auto_deploy":     schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether every push to the branch is built and deployed."},
			"url":             dsString("The app's address."),
			"hostname":        dsString("The app's host name."),
			"database_id":     dsString("The managed Postgres attached to the app, empty if none."),
			"release":         schema.Int64Attribute{Computed: true, MarkdownDescription: "The number of the newest release."},
			"env_keys":        schema.ListAttribute{ElementType: types.StringType, Computed: true, MarkdownDescription: "Names of the environment variables."},
			"domains":         schema.ListAttribute{ElementType: types.StringType, Computed: true, MarkdownDescription: "Host names the app is served on."},
			"processes": schema.ListNestedAttribute{
				Computed: true, MarkdownDescription: "The app's processes.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"type":         dsString("`web`, `worker` or `cron`."),
					"size":         dsString("`xs`, `s`, `m` or `l`."),
					"replicas":     schema.Int64Attribute{Computed: true, MarkdownDescription: "Replicas (when not autoscaling)."},
					"autoscale":    schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the process scales on its own."},
					"min_replicas": schema.Int64Attribute{Computed: true, MarkdownDescription: "Fewest replicas when autoscaling."},
					"max_replicas": schema.Int64Attribute{Computed: true, MarkdownDescription: "Most replicas when autoscaling."},
					"command":      schema.ListAttribute{ElementType: types.StringType, Computed: true, MarkdownDescription: "The command, if it replaces the image's."},
					"port":         schema.Int64Attribute{Computed: true, MarkdownDescription: "web only: the port it listens on."},
					"schedule":     dsString("cron only: the schedule."),
				}},
			},
		}),
	}
}

func (d *appDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *appDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.configure(req.ProviderData, &resp.Diagnostics)
}

func (d *appDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m appDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	project := d.projectID(m.ProjectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	a, err := lookup(ctx, d.client(), project, "apps", nil, m.ID.ValueString(), m.Name.ValueString(),
		false, func(client.App) bool { return false }, "app")
	if err != nil {
		apiError(&resp.Diagnostics, "Looking up the app", err)
		return
	}
	if a.State == "deleted" {
		resp.Diagnostics.AddError("Looking up the app", "The app was deleted.")
		return
	}
	m.ProjectID = types.StringValue(a.ProjectID)
	m.ID = types.StringValue(a.ID)
	m.Name = types.StringValue(a.Name)
	m.TRN = types.StringValue(a.TRN)
	m.Description = types.StringValue(a.Description)
	m.Tags = tagsValue(a.Tags)
	m.State = types.StringValue(a.State)
	m.Region = types.StringValue(a.Region)
	m.Zone = zoneValue(a.Zone)
	m.VPCID = types.StringValue(a.VPCID)
	m.SubnetID = types.StringValue(a.SubnetID)
	m.Source = types.StringValue(a.Source)
	m.Image = types.StringValue(a.Image)
	m.GithubRepo = types.StringValue(a.GithubRepo)
	m.GithubBranch = types.StringValue(a.GithubBranch)
	m.GithubRootDir = types.StringValue(a.RootDir)
	m.AutoDeploy = types.BoolValue(a.AutoDeploy)
	m.URL = types.StringValue(a.URL)
	m.Hostname = types.StringValue(a.Hostname)
	m.DatabaseID = types.StringValue("")
	if a.DatabaseID != nil {
		m.DatabaseID = types.StringValue(*a.DatabaseID)
	}
	m.Release = types.Int64Null()
	if a.Release != nil {
		m.Release = types.Int64Value(a.Release.Number)
	}
	m.EnvKeys = stringListValue(a.EnvKeys)
	hosts := make([]string, 0, len(a.Domains))
	for _, dom := range a.Domains {
		hosts = append(hosts, dom.Hostname)
	}
	m.Domains = stringListValue(hosts)
	procs := make([]attr.Value, 0, len(a.Processes))
	for _, p := range a.Processes {
		procs = append(procs, types.ObjectValueMust(appDataProcessAttrTypes, map[string]attr.Value{
			"type": types.StringValue(p.Type), "size": types.StringValue(p.Size),
			"replicas": types.Int64Value(p.Replicas), "autoscale": types.BoolValue(p.Autoscale),
			"min_replicas": types.Int64Value(p.MinReplicas), "max_replicas": types.Int64Value(p.MaxReplicas),
			"command": stringListValue(p.Command), "port": optInt(p.Port), "schedule": optString(p.Schedule),
		}))
	}
	m.Processes = types.ListValueMust(types.ObjectType{AttrTypes: appDataProcessAttrTypes}, procs)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
