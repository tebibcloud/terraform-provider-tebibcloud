package provider

import (
	"context"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/tebibcloud/terraform-provider-tebibcloud/internal/client"
)

// -- tebibcloud_app_database_attachment ----------------------------------------------------------

type appDatabaseAttachmentResource struct{ base }

type appDatabaseAttachmentModel struct {
	ID         types.String   `tfsdk:"id"`
	ProjectID  types.String   `tfsdk:"project_id"`
	AppID      types.String   `tfsdk:"app_id"`
	DatabaseID types.String   `tfsdk:"database_id"`
	Password   types.String   `tfsdk:"password"`
	Timeouts   timeouts.Value `tfsdk:"timeouts"`
}

func newAppDatabaseAttachmentResource() resource.Resource { return &appDatabaseAttachmentResource{} }

func (r *appDatabaseAttachmentResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_app_database_attachment"
}

func (r *appDatabaseAttachmentResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Attaches a managed Postgres database to an app: the app gets a `DATABASE_URL` " +
			"variable. The database must be in the same project and region. The `password` is the database " +
			"owner's, used once to build the connection string; it is write-only, so it is not kept " +
			"in the plan or the state. An app has one database at a time.",
		Attributes: map[string]schema.Attribute{
			"id":         idAttr("The app's ID (an app has at most one attachment)."),
			"project_id": projectIDAttr(),
			"app_id": schema.StringAttribute{
				Required: true, MarkdownDescription: "The app's ID. Changing it replaces the attachment.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"database_id": schema.StringAttribute{
				Required: true, MarkdownDescription: "The database's ID (`pgdb-...`). Changing it replaces the attachment.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"password": schema.StringAttribute{
				Required: true, Sensitive: true, WriteOnly: true,
				MarkdownDescription: "The database owner's password (`tebibcloud_database.<name>.password`). " +
					"Write-only: it is sent when the attachment is made and never stored in the plan or the " +
					"state (needs Terraform 1.11 or later). Changing it later does nothing; to attach again " +
					"with a new password, replace the attachment.",
				Validators: []validator.String{stringvalidator.LengthBetween(1, 256)},
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Delete: true}),
		},
	}
}

func (r *appDatabaseAttachmentResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

// ImportState takes "<app_id>" or "<project_id>/<app_id>". The password is not known after an import.
func (r *appDatabaseAttachmentResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importProjectScoped(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		return
	}
	var id types.String
	resp.Diagnostics.Append(resp.State.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("app_id"), id)...)
}

func (r *appDatabaseAttachmentResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan appDatabaseAttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(plan.ProjectID, &resp.Diagnostics)
	d, ds := plan.Timeouts.Create(ctx, 20*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	p := appPath(project, plan.AppID.ValueString())
	// A write-only value is in the configuration only.
	var password types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("password"), &password)...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := client.AppDatabaseAttachIn{DatabaseID: plan.DatabaseID.ValueString(), Password: password.ValueString()}
	err := r.client().RetryConflict(ctx, conflictWindow, func() error { return r.client().Put(ctx, p+"/database", body, nil) })
	if err != nil {
		apiError(&resp.Diagnostics, "Attaching the database to the app", err)
		return
	}
	plan.ID, plan.ProjectID = plan.AppID, types.StringValue(project)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if _, err := client.Wait[client.App](ctx, r.client(), p, nil); err != nil {
		waitError(&resp.Diagnostics, "the app", err)
	}
}

func (r *appDatabaseAttachmentResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state appDatabaseAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(state.ProjectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	var app client.App
	err := r.client().Get(ctx, appPath(project, state.AppID.ValueString()), &app)
	if client.IsNotFound(err) || (err == nil && (app.State == "deleted" || app.DatabaseID == nil)) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		apiError(&resp.Diagnostics, "Reading the app", err)
		return
	}
	state.ID, state.ProjectID = types.StringValue(app.ID), types.StringValue(app.ProjectID)
	state.DatabaseID = types.StringValue(*app.DatabaseID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only runs for the timeouts: every other attribute replaces the attachment.
func (r *appDatabaseAttachmentResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan appDatabaseAttachmentModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *appDatabaseAttachmentResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state appDatabaseAttachmentModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 20*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	p := appPath(state.ProjectID.ValueString(), state.AppID.ValueString())
	err := r.client().RetryConflict(ctx, conflictWindow, func() error { return r.client().Delete(ctx, p+"/database", nil) })
	if client.IsNotFound(err) {
		return
	}
	if err != nil {
		apiError(&resp.Diagnostics, "Detaching the database from the app", err)
		return
	}
	if _, err := client.Wait[client.App](ctx, r.client(), p, nil); err != nil && !client.IsNotFound(err) {
		waitError(&resp.Diagnostics, "the app", err)
	}
}

// -- tebibcloud_app_domain -----------------------------------------------------------------------

type appDomainResource struct{ base }

type appDomainModel struct {
	ID            types.String   `tfsdk:"id"`
	ProjectID     types.String   `tfsdk:"project_id"`
	AppID         types.String   `tfsdk:"app_id"`
	Hostname      types.String   `tfsdk:"hostname"`
	Kind          types.String   `tfsdk:"kind"`
	Status        types.String   `tfsdk:"status"`
	StatusReason  types.String   `tfsdk:"status_reason"`
	Verified      types.Bool     `tfsdk:"verified"`
	CNAMETarget   types.String   `tfsdk:"cname_target"`
	CertificateID types.String   `tfsdk:"certificate_id"`
	Timeouts      timeouts.Value `tfsdk:"timeouts"`
}

func newAppDomainResource() resource.Resource { return &appDomainResource{} }

func (r *appDomainResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_app_domain"
}

func (r *appDomainResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A domain an app is served on, with a certificate issued for it. The name must " +
			"be in a DNS zone of your organization. A name outside the platform's own domain also needs a " +
			"CNAME record pointing at `cname_target`; the domain stays `pending` until the certificate is " +
			"issued, and the resource does not wait for it.",
		Attributes: map[string]schema.Attribute{
			"id":         idAttr("Domain ID."),
			"project_id": projectIDAttr(),
			"app_id": schema.StringAttribute{
				Required: true, MarkdownDescription: "The app's ID. Changing it replaces the domain.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"hostname": schema.StringAttribute{
				Required: true, MarkdownDescription: "The name, e.g. `www.example.com`. Changing it replaces the domain.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.LengthBetween(1, 253)},
			},
			"kind":           computedString("`default` for the app's own name, `custom` for yours."),
			"status":         volatileString("`active`, `pending` (certificate being issued) or `failed`."),
			"status_reason":  volatileString("Why a custom domain is not active."),
			"verified":       volatileBool("True once the domain's certificate is issued."),
			"cname_target":   volatileString("For a custom domain: point a CNAME record at this host."),
			"certificate_id": volatileString("The certificate issued for the domain."),
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Delete: true}),
		},
	}
}

func (r *appDomainResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

// ImportState takes "<app_id>/<domain_id>" or "<project_id>/<app_id>/<domain_id>".
func (r *appDomainResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if parts := splitIDOptional(req.ID); len(parts) == 2 {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("app_id"), parts[0])...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
		return
	} else if len(parts) == 3 {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), parts[0])...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("app_id"), parts[1])...)
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[2])...)
		return
	}
	resp.Diagnostics.AddError("Invalid import ID",
		"Expected <app_id>/<domain_id> or <project_id>/<app_id>/<domain_id>, got "+req.ID+".")
}

func splitIDOptional(id string) []string {
	parts := strings.Split(id, "/")
	for _, p := range parts {
		if p == "" {
			return nil
		}
	}
	return parts
}

func (m *appDomainModel) fromAPI(d client.AppDomain) {
	m.ID = types.StringValue(d.ID)
	m.Hostname = types.StringValue(d.Hostname)
	m.Kind = types.StringValue(d.Kind)
	m.Status = types.StringValue(d.Status)
	m.StatusReason = types.StringValue(d.StatusReason)
	m.Verified = types.BoolValue(d.Verified)
	m.CNAMETarget = optString(d.CNAMETarget)
	m.CertificateID = optString(d.CertificateID)
}

func (r *appDomainResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan appDomainModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(plan.ProjectID, &resp.Diagnostics)
	d, ds := plan.Timeouts.Create(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	var created client.AppDomain
	// Not retried: a replayed create would say the name is taken.
	err := r.client().Post(ctx, appPath(project, plan.AppID.ValueString())+"/domains",
		client.AppDomainIn{Hostname: plan.Hostname.ValueString()}, &created)
	if err != nil {
		apiError(&resp.Diagnostics, "Adding the domain", err)
		return
	}
	plan.ProjectID = types.StringValue(project)
	plan.fromAPI(created)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *appDomainResource) find(ctx context.Context, project, appID, id string) (*client.AppDomain, error) {
	domains, err := client.GetList[client.AppDomain](ctx, r.client(), appPath(project, appID)+"/domains", nil)
	if err != nil {
		return nil, err
	}
	for i := range domains {
		if domains[i].ID == id {
			return &domains[i], nil
		}
	}
	return nil, nil
}

func (r *appDomainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state appDomainModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(state.ProjectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	found, err := r.find(ctx, project, state.AppID.ValueString(), state.ID.ValueString())
	if client.IsNotFound(err) || (err == nil && found == nil) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		apiError(&resp.Diagnostics, "Reading the domain", err)
		return
	}
	state.ProjectID = types.StringValue(project)
	state.fromAPI(*found)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update only runs for the timeouts: the name and the app replace the domain.
func (r *appDomainResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan appDomainModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *appDomainResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state appDomainModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	p := client.ProjectPath(state.ProjectID.ValueString(), "apps", state.AppID.ValueString(), "domains", state.ID.ValueString())
	err := r.client().RetryConflict(ctx, conflictWindow, func() error { return r.client().Delete(ctx, p, nil) })
	if err != nil && !client.IsNotFound(err) {
		apiError(&resp.Diagnostics, "Removing the domain", err)
	}
}
