package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/tebibcloud/terraform-provider-tebibcloud/internal/client"
)

// Load balancers (ADR 0040). Target groups, listeners and targets live inside the load
// balancer in the API; each is its own resource here (like security group rules), so one
// can change without touching the others. Every change answers with the whole load
// balancer, which then settles while its instances pick the change up.

func lbPath(project, id string) string { return client.ProjectPath(project, "load-balancers", id) }

func lbProtocol(desc string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true, Computed: true, Default: stringdefault.StaticString("tcp"),
		MarkdownDescription: desc,
		Validators:          []validator.String{stringvalidator.OneOf("tcp", "http", "https")},
	}
}

func portAttr(desc string, replace bool) schema.Int64Attribute {
	a := schema.Int64Attribute{
		Required: true, MarkdownDescription: desc,
		Validators: []validator.Int64{int64validator.Between(1, 65535)},
	}
	if replace {
		a.PlanModifiers = []planmodifier.Int64{int64planmodifier.RequiresReplace()}
	}
	return a
}

// waitLB waits for the load balancer to settle after a change to it or to one of its parts.
func waitLB(ctx context.Context, c *client.Client, p string, diags *diag.Diagnostics) *client.LoadBalancer {
	lb, err := client.Wait[client.LoadBalancer](ctx, c, p, nil)
	if err != nil {
		waitError(diags, "the load balancer", err)
		return nil
	}
	return lb
}

// getLB reads a load balancer; nil (and no error) when it is gone.
func getLB(ctx context.Context, c *client.Client, p string, diags *diag.Diagnostics) (*client.LoadBalancer, bool) {
	var lb client.LoadBalancer
	err := c.Get(ctx, p, &lb)
	if client.IsNotFound(err) || (err == nil && lb.State == "deleted") {
		return nil, true
	}
	if err != nil {
		apiError(diags, "Reading the load balancer", err)
		return nil, false
	}
	return &lb, true
}

// splitLBImport parses "[<project_id>/]<load_balancer_id>/<id>[/<id>]" into the project (or
// "") and n IDs.
func splitLBImport(id string, n int, format string, diags *diag.Diagnostics) (string, []string) {
	parts := strings.Split(id, "/")
	project := ""
	if len(parts) == n+1 {
		project, parts = parts[0], parts[1:]
	}
	if len(parts) != n {
		diags.AddError("Invalid import ID", fmt.Sprintf("Expected %s or <project_id>/%s, got %q.", format, format, id))
		return "", nil
	}
	for _, p := range parts {
		if p == "" {
			diags.AddError("Invalid import ID", fmt.Sprintf("Expected %s or <project_id>/%s, got %q.", format, format, id))
			return "", nil
		}
	}
	return project, parts
}

// -- tebibcloud_load_balancer --------------------------------------------------------------------

type loadBalancerResource struct{ base }

type loadBalancerModel struct {
	projectMeta
	Region           types.String   `tfsdk:"region"`
	Zone             types.String   `tfsdk:"zone"`
	Scheme           types.String   `tfsdk:"scheme"`
	SubnetID         types.String   `tfsdk:"subnet_id"`
	PublicIPID       types.String   `tfsdk:"public_ip_id"`
	SecurityGroupIDs types.Set      `tfsdk:"security_group_ids"`
	VpcID            types.String   `tfsdk:"vpc_id"`
	Address          types.String   `tfsdk:"address"`
	PublicAddress    types.String   `tfsdk:"public_address"`
	NodesDesired     types.Int64    `tfsdk:"nodes_desired"`
	NodesReady       types.Int64    `tfsdk:"nodes_ready"`
	Timeouts         timeouts.Value `tfsdk:"timeouts"`
}

func newLoadBalancerResource() resource.Resource { return &loadBalancerResource{} }

func (r *loadBalancerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_load_balancer"
}

func (r *loadBalancerResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A layer 4 (TCP) / layer 7 (HTTP) load balancer in a VPC. Add " +
			"`tebibcloud_load_balancer_target_group`, `tebibcloud_load_balancer_listener` and " +
			"`tebibcloud_load_balancer_target` resources to it. A public load balancer has a public " +
			"IPv4 address; an internal one only its VPC address.",
		Attributes: mergeAttrs(metaAttrs("load balancers", "Load balancer ID (`lb-...`)."), map[string]schema.Attribute{
			"scheme": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("public"),
				MarkdownDescription: "`public` (default): a public IPv4 address; `internal`: the VPC " +
					"address only. Changing it replaces the load balancer.",
				Validators:    []validator.String{stringvalidator.OneOf("public", "internal")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"subnet_id": optionalComputedReplace("Subnet to place it in (`subnet-...`). Default: the " +
				"default VPC's default subnet. Changing it replaces the load balancer."),
			"public_ip_id": optionalComputedReplace("Public only: an allocated, unassociated " +
				"`tebibcloud_public_ip` to use. Default: one is allocated and released with the load " +
				"balancer. Changing it replaces the load balancer."),
			"security_group_ids": schema.SetAttribute{
				ElementType: types.StringType, Optional: true, Computed: true,
				MarkdownDescription: "Security groups (1-5) that filter traffic to the listeners. " +
					"Default: the VPC's default security group. Changes in place.",
				Validators:    []validator.Set{setvalidator.SizeBetween(1, 5)},
				PlanModifiers: []planmodifier.Set{setplanmodifier.UseStateForUnknown()},
			},
			"region":         regionAttr("the subnet's VPC region"),
			"zone":           zoneAttr(),
			"vpc_id":         computedString("The VPC it is in."),
			"address":        computedString("Its address inside the VPC (from 100.68.0.0/16)."),
			"public_address": computedString("Its public IPv4 address (public load balancers)."),
			"nodes_desired":  volatileInt("Load balancer instances it should run."),
			"nodes_ready":    volatileInt("Load balancer instances running and ready."),
		}),
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *loadBalancerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

func (r *loadBalancerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importProjectScoped(ctx, req, resp)
}

func (m *loadBalancerModel) fromAPI(lb *client.LoadBalancer) {
	m.projectMeta.fromAPI(lb.Meta)
	m.Region = types.StringValue(lb.Region)
	m.Zone = zoneValue(lb.Zone)
	m.Scheme = types.StringValue(lb.Scheme)
	m.SubnetID = types.StringValue(lb.SubnetID)
	m.PublicIPID = optString(lb.PublicIPID)
	m.SecurityGroupIDs = stringSetValue(lb.SecurityGroupIDs)
	m.VpcID = types.StringValue(lb.VpcID)
	m.Address = optString(lb.Address)
	m.PublicAddress = optString(lb.PublicAddress)
	m.NodesDesired = types.Int64Value(lb.Nodes.Desired)
	m.NodesReady = types.Int64Value(lb.Nodes.Ready)
}

func (r *loadBalancerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan loadBalancerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(plan.ProjectID, &resp.Diagnostics)
	d, ds := plan.Timeouts.Create(ctx, 20*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	body := client.LoadBalancerIn{
		Name: plan.Name.ValueString(), Scheme: plan.Scheme.ValueString(),
		Region: strPtr(plan.Region), Zone: strPtr(plan.Zone),
		SubnetID: strPtr(plan.SubnetID), PublicIPID: strPtr(plan.PublicIPID),
		Description: plan.Description.ValueString(), Tags: tagsFrom(ctx, plan.Tags, &resp.Diagnostics),
	}
	if !plan.SecurityGroupIDs.IsNull() && !plan.SecurityGroupIDs.IsUnknown() {
		body.SecurityGroupIDs = stringsFromSet(ctx, plan.SecurityGroupIDs, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	var lb client.LoadBalancer
	if err := r.client().Create(ctx, client.ProjectPath(project, "load-balancers"), body, &lb); err != nil {
		apiError(&resp.Diagnostics, "Creating the load balancer", err)
		return
	}
	plan.fromAPI(&lb)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	settled, err := client.WaitCreated[client.LoadBalancer](ctx, r.client(), lbPath(project, lb.ID), nil)
	if settled != nil {
		plan.fromAPI(settled)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	if err != nil {
		createWaitError(&resp.Diagnostics, "the load balancer", err)
	}
}

func (r *loadBalancerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state loadBalancerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	project := r.projectID(state.ProjectID, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	lb, ok := getLB(ctx, r.client(), lbPath(project, state.ID.ValueString()), &resp.Diagnostics)
	if !ok {
		return
	}
	if lb == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromAPI(lb)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *loadBalancerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state loadBalancerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := plan.Timeouts.Update(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	c := r.client()
	p := lbPath(state.ProjectID.ValueString(), state.ID.ValueString())
	if patch := tagsPatch(ctx, plan.projectMeta, state.projectMeta, &resp.Diagnostics); patch != nil {
		if err := c.Patch(ctx, p, patch, nil); err != nil {
			apiError(&resp.Diagnostics, "Updating the load balancer", err)
			return
		}
	}
	if !plan.SecurityGroupIDs.IsUnknown() && !plan.SecurityGroupIDs.Equal(state.SecurityGroupIDs) {
		ids := stringsFromSet(ctx, plan.SecurityGroupIDs, &resp.Diagnostics)
		err := c.RetryConflict(ctx, conflictWindow, func() error {
			return c.Put(ctx, p+"/security-groups", map[string][]string{"security_group_ids": ids}, nil)
		})
		if err != nil {
			apiError(&resp.Diagnostics, "Changing the load balancer's security groups", err)
			return
		}
	}
	lb := waitLB(ctx, c, p, &resp.Diagnostics)
	if lb == nil {
		return
	}
	plan.fromAPI(lb)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *loadBalancerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state loadBalancerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 20*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	if err := deleteAndWait[client.LoadBalancer](ctx, r.client(), lbPath(state.ProjectID.ValueString(), state.ID.ValueString())); err != nil {
		apiError(&resp.Diagnostics, "Deleting the load balancer", err)
	}
}

// -- tebibcloud_load_balancer_target_group -------------------------------------------------------

type targetGroupResource struct{ base }

type targetGroupModel struct {
	ID             types.String   `tfsdk:"id"`
	ProjectID      types.String   `tfsdk:"project_id"`
	LoadBalancerID types.String   `tfsdk:"load_balancer_id"`
	Name           types.String   `tfsdk:"name"`
	Protocol       types.String   `tfsdk:"protocol"`
	Port           types.Int64    `tfsdk:"port"`
	Algorithm      types.String   `tfsdk:"algorithm"`
	ProxyProtocol  types.Bool     `tfsdk:"proxy_protocol"`
	HealthCheck    types.Object   `tfsdk:"health_check"`
	VerifyBackend  types.Bool     `tfsdk:"verify_backend"`
	CABundle       types.String   `tfsdk:"ca_bundle"`
	ServerName     types.String   `tfsdk:"server_name"`
	Timeouts       timeouts.Value `tfsdk:"timeouts"`
}

type healthCheckModel struct {
	Protocol           types.String `tfsdk:"protocol"`
	Port               types.Int64  `tfsdk:"port"`
	Path               types.String `tfsdk:"path"`
	Matcher            types.String `tfsdk:"matcher"`
	IntervalSeconds    types.Int64  `tfsdk:"interval_seconds"`
	TimeoutSeconds     types.Int64  `tfsdk:"timeout_seconds"`
	HealthyThreshold   types.Int64  `tfsdk:"healthy_threshold"`
	UnhealthyThreshold types.Int64  `tfsdk:"unhealthy_threshold"`
}

var healthCheckTypes = map[string]attr.Type{
	"protocol": types.StringType, "port": types.Int64Type, "path": types.StringType,
	"matcher": types.StringType, "interval_seconds": types.Int64Type, "timeout_seconds": types.Int64Type,
	"healthy_threshold": types.Int64Type, "unhealthy_threshold": types.Int64Type,
}

func healthCheckValue(h client.HealthCheck) types.Object {
	return types.ObjectValueMust(healthCheckTypes, map[string]attr.Value{
		"protocol": types.StringValue(h.Protocol), "port": optInt(h.Port),
		"path": types.StringValue(h.Path), "matcher": types.StringValue(h.Matcher),
		"interval_seconds": types.Int64Value(h.IntervalSeconds), "timeout_seconds": types.Int64Value(h.TimeoutSeconds),
		"healthy_threshold": types.Int64Value(h.HealthyThreshold), "unhealthy_threshold": types.Int64Value(h.UnhealthyThreshold),
	})
}

// defaultHealthCheck is the API's default: a TCP connect to the traffic port.
var defaultHealthCheck = healthCheckValue(client.HealthCheck{
	Protocol: "tcp", Path: "/", Matcher: "200-399", IntervalSeconds: 10, TimeoutSeconds: 5,
	HealthyThreshold: 3, UnhealthyThreshold: 3,
})

func healthCheckIn(ctx context.Context, o types.Object, diags *diag.Diagnostics) *client.HealthCheckIn {
	if o.IsNull() || o.IsUnknown() {
		return nil
	}
	var h healthCheckModel
	diags.Append(o.As(ctx, &h, basetypes.ObjectAsOptions{})...)
	return &client.HealthCheckIn{
		Protocol: h.Protocol.ValueString(), Port: int64Ptr(h.Port), Path: h.Path.ValueString(),
		Matcher: h.Matcher.ValueString(), IntervalSeconds: h.IntervalSeconds.ValueInt64(),
		TimeoutSeconds: h.TimeoutSeconds.ValueInt64(), HealthyThreshold: h.HealthyThreshold.ValueInt64(),
		UnhealthyThreshold: h.UnhealthyThreshold.ValueInt64(),
	}
}

func newTargetGroupResource() resource.Resource { return &targetGroupResource{} }

func (r *targetGroupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_load_balancer_target_group"
}

func (r *targetGroupResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	threshold := func(desc string) schema.Int64Attribute {
		return schema.Int64Attribute{
			Optional: true, Computed: true, Default: int64default.StaticInt64(3), MarkdownDescription: desc,
			Validators: []validator.Int64{int64validator.Between(2, 10)},
		}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A target group of a load balancer: the VMs (`tebibcloud_load_balancer_target`) " +
			"that listeners forward to, how traffic is spread over them and how their health is checked.",
		Attributes: map[string]schema.Attribute{
			"id":               idAttr("Target group ID (`lbtg-...`)."),
			"project_id":       projectIDAttr(),
			"load_balancer_id": replaceString("Load balancer ID (`lb-...`). Changing it replaces the target group.", true),
			"name": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Name, unique in the load balancer. Changes in place.",
			},
			"protocol": lbProtocol("`tcp` (default), `http` or `https` (TLS from the load balancer to the targets). " +
				"Changes in place, to a protocol every listener using the group can forward to."),
			"port": portAttr("Port on the targets (1-65535), unless a target sets its own. Changes in place.", false),
			"algorithm": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("round_robin"),
				MarkdownDescription: "`round_robin` (default), `least_connections` or `source_ip`.",
				Validators:          []validator.String{stringvalidator.OneOf("round_robin", "least_connections", "source_ip")},
			},
			"proxy_protocol": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "TCP only: send a PROXY protocol v2 header to the targets. Default: `false`.",
			},
			"verify_backend": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "`https` groups: check the targets' certificates. Default `false`: any " +
					"certificate is accepted, self-signed ones included. Needs `server_name`.",
			},
			"ca_bundle": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				MarkdownDescription: "`https` groups with `verify_backend`: the PEM CA certificates (up to 32 KiB; " +
					"not secret) the targets' certificates must chain to. Empty: the system trust store.",
			},
			"server_name": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				MarkdownDescription: "`https` groups: the name sent as SNI to the targets, and the name their " +
					"certificate must carry when `verify_backend` is on.",
			},
			"health_check": schema.SingleNestedAttribute{
				Optional: true, Computed: true, Default: objectdefault.StaticValue(defaultHealthCheck),
				MarkdownDescription: "How target health is checked. Default: a TCP connect to the traffic port every 10 seconds.",
				Attributes: map[string]schema.Attribute{
					"protocol": schema.StringAttribute{
						Optional: true, Computed: true, Default: stringdefault.StaticString("tcp"),
						MarkdownDescription: "`tcp` (default: a connect), `http` (a GET of `path`) or `https` (the same over TLS).",
						Validators:          []validator.String{stringvalidator.OneOf("tcp", "http", "https")},
					},
					"port": schema.Int64Attribute{
						Optional: true, MarkdownDescription: "Port to check. Default: the traffic port.",
						Validators: []validator.Int64{int64validator.Between(1, 65535)},
					},
					"path": schema.StringAttribute{
						Optional: true, Computed: true, Default: stringdefault.StaticString("/"),
						MarkdownDescription: "HTTP checks: the path to GET. Default: `/`.",
					},
					"matcher": schema.StringAttribute{
						Optional: true, Computed: true, Default: stringdefault.StaticString("200-399"),
						MarkdownDescription: "HTTP checks: expected status codes, e.g. `200` or `200-399` (default).",
					},
					"interval_seconds": schema.Int64Attribute{
						Optional: true, Computed: true, Default: int64default.StaticInt64(10),
						MarkdownDescription: "Seconds between checks (5-300). Default: 10.",
						Validators:          []validator.Int64{int64validator.Between(5, 300)},
					},
					"timeout_seconds": schema.Int64Attribute{
						Optional: true, Computed: true, Default: int64default.StaticInt64(5),
						MarkdownDescription: "Seconds a check may take (2-120). Default: 5.",
						Validators:          []validator.Int64{int64validator.Between(2, 120)},
					},
					"healthy_threshold":   threshold("Checks in a row that make a target healthy (2-10). Default: 3."),
					"unhealthy_threshold": threshold("Checks in a row that make a target unhealthy (2-10). Default: 3."),
				},
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *targetGroupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

// ImportState accepts [<project_id>/]<load_balancer_id>/<target_group_id>.
func (r *targetGroupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	project, parts := splitLBImport(req.ID, 2, "<load_balancer_id>/<target_group_id>", &resp.Diagnostics)
	if parts == nil {
		return
	}
	if project != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), project)...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("load_balancer_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

func (m *targetGroupModel) lbPath() string {
	return lbPath(m.ProjectID.ValueString(), m.LoadBalancerID.ValueString())
}

func (m *targetGroupModel) fromAPI(g *client.TargetGroup) {
	m.ID = types.StringValue(g.ID)
	m.Name = types.StringValue(g.Name)
	m.Protocol = types.StringValue(g.Protocol)
	m.Port = types.Int64Value(g.Port)
	m.Algorithm = types.StringValue(g.Algorithm)
	m.ProxyProtocol = types.BoolValue(g.ProxyProtocol)
	m.HealthCheck = healthCheckValue(g.HealthCheck)
	m.VerifyBackend = types.BoolValue(g.VerifyBackend)
	m.CABundle = types.StringValue(g.CABundle)
	m.ServerName = types.StringValue(g.ServerName)
}

func findGroup(lb *client.LoadBalancer, match func(*client.TargetGroup) bool) *client.TargetGroup {
	for i := range lb.TargetGroups {
		if match(&lb.TargetGroups[i]) {
			return &lb.TargetGroups[i]
		}
	}
	return nil
}

func (r *targetGroupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan targetGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ProjectID = types.StringValue(r.projectID(plan.ProjectID, &resp.Diagnostics))
	d, ds := plan.Timeouts.Create(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	body := client.TargetGroupIn{
		Name: plan.Name.ValueString(), Protocol: plan.Protocol.ValueString(), Port: plan.Port.ValueInt64(),
		Algorithm: plan.Algorithm.ValueString(), ProxyProtocol: plan.ProxyProtocol.ValueBool(),
		HealthCheck:   healthCheckIn(ctx, plan.HealthCheck, &resp.Diagnostics),
		VerifyBackend: plan.VerifyBackend.ValueBool(), CABundle: plan.CABundle.ValueString(),
		ServerName: plan.ServerName.ValueString(),
	}
	if resp.Diagnostics.HasError() {
		return
	}
	c := r.client()
	var lb client.LoadBalancer
	if err := c.Post(ctx, plan.lbPath()+"/target-groups", body, &lb); err != nil {
		apiError(&resp.Diagnostics, "Creating the target group", err)
		return
	}
	g := findGroup(&lb, func(g *client.TargetGroup) bool { return g.Name == plan.Name.ValueString() })
	if g == nil {
		resp.Diagnostics.AddError("Creating the target group",
			"The API accepted the target group but its answer doesn't list it. Import it with its ID.")
		return
	}
	plan.fromAPI(g)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	waitLB(ctx, c, plan.lbPath(), &resp.Diagnostics)
}

func (r *targetGroupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state targetGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.ProjectID = types.StringValue(r.projectID(state.ProjectID, &resp.Diagnostics))
	if resp.Diagnostics.HasError() {
		return
	}
	lb, ok := getLB(ctx, r.client(), state.lbPath(), &resp.Diagnostics)
	if !ok {
		return
	}
	var g *client.TargetGroup
	if lb != nil {
		g = findGroup(lb, func(g *client.TargetGroup) bool { return g.ID == state.ID.ValueString() })
	}
	if g == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromAPI(g)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *targetGroupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state targetGroupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := plan.Timeouts.Update(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	var patch client.TargetGroupPatch
	if !plan.Name.Equal(state.Name) {
		patch.Name = ptr(plan.Name.ValueString())
	}
	if !plan.Protocol.Equal(state.Protocol) {
		patch.Protocol = ptr(plan.Protocol.ValueString())
	}
	if !plan.VerifyBackend.Equal(state.VerifyBackend) {
		patch.VerifyBackend = ptr(plan.VerifyBackend.ValueBool())
	}
	if !plan.CABundle.Equal(state.CABundle) {
		patch.CABundle = ptr(plan.CABundle.ValueString())
	}
	if !plan.ServerName.Equal(state.ServerName) {
		patch.ServerName = ptr(plan.ServerName.ValueString())
	}
	if !plan.Port.Equal(state.Port) {
		patch.Port = ptr(plan.Port.ValueInt64())
	}
	if !plan.Algorithm.Equal(state.Algorithm) {
		patch.Algorithm = ptr(plan.Algorithm.ValueString())
	}
	if !plan.ProxyProtocol.Equal(state.ProxyProtocol) {
		patch.ProxyProtocol = ptr(plan.ProxyProtocol.ValueBool())
	}
	if !plan.HealthCheck.Equal(state.HealthCheck) {
		patch.HealthCheck = healthCheckIn(ctx, plan.HealthCheck, &resp.Diagnostics)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	c := r.client()
	var lb client.LoadBalancer
	if err := c.Patch(ctx, state.lbPath()+"/target-groups/"+state.ID.ValueString(), patch, &lb); err != nil {
		apiError(&resp.Diagnostics, "Updating the target group", err)
		return
	}
	if g := findGroup(&lb, func(g *client.TargetGroup) bool { return g.ID == state.ID.ValueString() }); g != nil {
		plan.fromAPI(g)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	waitLB(ctx, c, state.lbPath(), &resp.Diagnostics)
}

func (r *targetGroupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state targetGroupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	deleteLBPart(ctx, r.client(), state.lbPath(), "/target-groups/"+state.ID.ValueString(), "the target group", &resp.Diagnostics)
}

// deleteLBPart deletes a part of a load balancer. 409s are retried for a while: a listener
// that forwards to a target group may be being deleted in the same apply.
func deleteLBPart(ctx context.Context, c *client.Client, lbp, rest, what string, diags *diag.Diagnostics) {
	err := c.RetryConflict(ctx, conflictWindow, func() error { return c.Delete(ctx, lbp+rest, nil) })
	if client.IsNotFound(err) {
		return // it, or the whole load balancer, is gone
	}
	if err != nil {
		apiError(diags, "Deleting "+what, err)
		return
	}
	if _, err := client.Wait[client.LoadBalancer](ctx, c, lbp, nil); err != nil && !client.IsNotFound(err) {
		waitError(diags, "the load balancer", err)
	}
}

// -- tebibcloud_load_balancer_listener -----------------------------------------------------------

type listenerResource struct{ base }

type listenerModel struct {
	ID             types.String   `tfsdk:"id"`
	ProjectID      types.String   `tfsdk:"project_id"`
	LoadBalancerID types.String   `tfsdk:"load_balancer_id"`
	Port           types.Int64    `tfsdk:"port"`
	Protocol       types.String   `tfsdk:"protocol"`
	TargetGroupID  types.String   `tfsdk:"target_group_id"`
	RedirectHTTPS  types.Bool     `tfsdk:"redirect_to_https"`
	RedirectPort   types.Int64    `tfsdk:"redirect_port"`
	Certificates   types.List     `tfsdk:"certificates"`
	Managed        types.Object   `tfsdk:"managed_certificate"`
	PendingCertID  types.String   `tfsdk:"pending_certificate_id"`
	TLSPolicy      types.String   `tfsdk:"tls_policy"`
	Status         types.String   `tfsdk:"status"`
	Timeouts       timeouts.Value `tfsdk:"timeouts"`
}

type managedCertModel struct {
	DomainNames   types.Set    `tfsdk:"domain_names"`
	Name          types.String `tfsdk:"name"`
	CreateRecords types.Bool   `tfsdk:"create_records"`
}

var managedCertTypes = map[string]attr.Type{
	"domain_names": types.SetType{ElemType: types.StringType}, "name": types.StringType,
	"create_records": types.BoolType,
}

func newListenerResource() resource.Resource { return &listenerResource{} }

func (r *listenerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_load_balancer_listener"
}

func (r *listenerResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A port a load balancer accepts traffic on, and the target group it forwards to.",
		Attributes: map[string]schema.Attribute{
			"id":               idAttr("Listener ID (`lbl-...`)."),
			"project_id":       projectIDAttr(),
			"load_balancer_id": replaceString("Load balancer ID (`lb-...`). Changing it replaces the listener.", true),
			"port":             portAttr("Port (1-65535), one listener per port. Changing it replaces the listener.", true),
			"protocol": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString("tcp"),
				MarkdownDescription: "`tcp` (default), `http` or `https`. Changing it replaces the listener. " +
					"A `tcp` listener needs a `tcp` target group; `http` and `https` listeners an `http` one, " +
					"or an `https` one (an `https` listener ends TLS here and sends plain HTTP, or TLS again, " +
					"to the targets).",
				Validators:    []validator.String{stringvalidator.OneOf("tcp", "http", "https")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"target_group_id": schema.StringAttribute{
				Optional: true, MarkdownDescription: "Target group to forward to (`lbtg-...`). Changes in place. " +
					"Not for a listener with `redirect_to_https`.",
			},
			"redirect_to_https": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "`http` listeners: answer every request with a 301 to HTTPS (the " +
					"Let's Encrypt HTTP-01 path is answered first). Such a listener has no target group.",
			},
			"tls_policy": schema.StringAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "`https` listeners: the TLS policy. Only `tls12-intermediate` (TLS 1.2 and 1.3, " +
					"the default) exists today. Changing it replaces the listener.",
				Validators: []validator.String{stringvalidator.OneOf("tls12-intermediate")},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplaceIfConfigured(), stringplanmodifier.UseStateForUnknown(),
				},
			},
			"redirect_port": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(443),
				MarkdownDescription: "The port the redirect points at. Default 443.",
			},
			"certificates": schema.ListAttribute{
				ElementType: types.StringType, Optional: true, Computed: true,
				MarkdownDescription: "`https` listeners: certificate IDs (`cert-...`, up to 5, issued), in order. " +
					"The first is the default; SNI picks the others. Changes in place. With " +
					"`managed_certificate` it holds the new certificate once it is issued.",
				Validators:    []validator.List{listvalidator.SizeAtMost(5)},
				PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
			},
			"managed_certificate": schema.SingleNestedAttribute{
				Optional: true,
				MarkdownDescription: "`https` listeners, instead of `certificates`: request a free managed " +
					"certificate for these names (in DNS zones hosted with TebibCloud, validated over DNS) " +
					"together with the listener. The listener is created at once, has `status` " +
					"`certificate_pending` and serves nothing until the certificate is issued; then it " +
					"is attached automatically. Changing it replaces the listener.",
				PlanModifiers: []planmodifier.Object{objectplanmodifier.RequiresReplace()},
				Attributes: map[string]schema.Attribute{
					"domain_names": schema.SetAttribute{
						ElementType: types.StringType, Required: true,
						MarkdownDescription: "Up to 5 names; `*.example.com` wildcards are allowed.",
						Validators:          []validator.Set{setvalidator.SizeBetween(1, 5)},
					},
					"name": schema.StringAttribute{
						Optional: true, MarkdownDescription: "The certificate's name. Default: made from the first name.",
					},
					"create_records": schema.BoolAttribute{
						Optional: true, Computed: true, Default: booldefault.StaticBool(true),
						MarkdownDescription: "Also create the missing `A` records of the names (not wildcards) in " +
							"their hosted zone, pointing at this load balancer. An existing record is never " +
							"changed. Default `true`.",
					},
				},
			},
			"pending_certificate_id": volatileString("The managed certificate the listener waits for (`cert-...`), until it is attached."),
			"status": volatileString("`active`, `certificate_pending` (waiting for the managed certificate), or " +
				"`no_certificate` for an https listener with nothing to serve."),
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *listenerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

// ImportState accepts [<project_id>/]<load_balancer_id>/<listener_id>.
func (r *listenerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	project, parts := splitLBImport(req.ID, 2, "<load_balancer_id>/<listener_id>", &resp.Diagnostics)
	if parts == nil {
		return
	}
	if project != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), project)...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("load_balancer_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

func (m *listenerModel) lbPath() string {
	return lbPath(m.ProjectID.ValueString(), m.LoadBalancerID.ValueString())
}

func (m *listenerModel) fromAPI(l *client.Listener) {
	m.ID = types.StringValue(l.ID)
	m.Port = types.Int64Value(l.Port)
	m.Protocol = types.StringValue(l.Protocol)
	m.TargetGroupID = types.StringPointerValue(l.TargetGroupID)
	m.RedirectHTTPS = types.BoolValue(l.RedirectToHTTPS)
	m.RedirectPort = types.Int64Value(l.RedirectPort)
	if l.Protocol == "https" {
		m.Certificates = stringListValue(l.CertificateIDs)
	} else if m.Certificates.IsUnknown() {
		m.Certificates = stringListValue(nil)
	}
	m.PendingCertID = types.StringPointerValue(l.PendingCertificateID)
	m.TLSPolicy = types.StringValue(l.TLSPolicy)
	m.Status = types.StringValue(l.Status)
}

func findListener(lb *client.LoadBalancer, match func(*client.Listener) bool) *client.Listener {
	for i := range lb.Listeners {
		if match(&lb.Listeners[i]) {
			return &lb.Listeners[i]
		}
	}
	return nil
}

func (r *listenerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan listenerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ProjectID = types.StringValue(r.projectID(plan.ProjectID, &resp.Diagnostics))
	d, ds := plan.Timeouts.Create(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	c := r.client()
	body := client.ListenerIn{Port: plan.Port.ValueInt64(), Protocol: plan.Protocol.ValueString(), TargetGroupID: plan.TargetGroupID.ValueString(),
		TLSPolicy: plan.TLSPolicy.ValueString()}
	if plan.RedirectHTTPS.ValueBool() {
		body.RedirectToHTTPS = true
		body.RedirectPort = plan.RedirectPort.ValueInt64()
	}
	if !plan.Certificates.IsNull() && !plan.Certificates.IsUnknown() {
		resp.Diagnostics.Append(plan.Certificates.ElementsAs(ctx, &body.Certificates, false)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	if !plan.Managed.IsNull() && !plan.Managed.IsUnknown() {
		var m managedCertModel
		resp.Diagnostics.Append(plan.Managed.As(ctx, &m, basetypes.ObjectAsOptions{})...)
		if resp.Diagnostics.HasError() {
			return
		}
		mc := &client.ManagedCertificateIn{CreateRecords: m.CreateRecords.IsNull() || m.CreateRecords.ValueBool()}
		resp.Diagnostics.Append(m.DomainNames.ElementsAs(ctx, &mc.DomainNames, false)...)
		if !m.Name.IsNull() && !m.Name.IsUnknown() {
			mc.Name = ptr(m.Name.ValueString())
		}
		body.ManagedCertificate = mc
	}
	var lb client.LoadBalancer
	if err := c.Post(ctx, plan.lbPath()+"/listeners", body, &lb); err != nil {
		apiError(&resp.Diagnostics, "Creating the listener", err)
		return
	}
	l := findListener(&lb, func(l *client.Listener) bool { return l.Port == plan.Port.ValueInt64() })
	if l == nil {
		resp.Diagnostics.AddError("Creating the listener",
			"The API accepted the listener but its answer doesn't list it. Import it with its ID.")
		return
	}
	plan.fromAPI(l)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	waitLB(ctx, c, plan.lbPath(), &resp.Diagnostics)
}

func (r *listenerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state listenerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.ProjectID = types.StringValue(r.projectID(state.ProjectID, &resp.Diagnostics))
	if resp.Diagnostics.HasError() {
		return
	}
	lb, ok := getLB(ctx, r.client(), state.lbPath(), &resp.Diagnostics)
	if !ok {
		return
	}
	var l *client.Listener
	if lb != nil {
		l = findListener(lb, func(l *client.Listener) bool { return l.ID == state.ID.ValueString() })
	}
	if l == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromAPI(l)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *listenerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state listenerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := plan.Timeouts.Update(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	c := r.client()
	plan.ID, plan.ProjectID = state.ID, state.ProjectID
	if !plan.TargetGroupID.Equal(state.TargetGroupID) || !plan.RedirectHTTPS.Equal(state.RedirectHTTPS) ||
		!plan.RedirectPort.Equal(state.RedirectPort) || !plan.Certificates.Equal(state.Certificates) {
		var lb client.LoadBalancer
		body := map[string]any{}
		if plan.RedirectHTTPS.ValueBool() {
			body["redirect_to_https"] = true
			body["redirect_port"] = plan.RedirectPort.ValueInt64()
		} else {
			if !plan.RedirectHTTPS.Equal(state.RedirectHTTPS) {
				body["redirect_to_https"] = false
			}
			if !plan.TargetGroupID.IsNull() {
				body["target_group_id"] = plan.TargetGroupID.ValueString()
			}
		}
		if !plan.Certificates.IsNull() && !plan.Certificates.Equal(state.Certificates) {
			var ids []string
			resp.Diagnostics.Append(plan.Certificates.ElementsAs(ctx, &ids, false)...)
			body["certificates"] = ids
		}
		if err := c.Patch(ctx, state.lbPath()+"/listeners/"+state.ID.ValueString(), body, &lb); err != nil {
			apiError(&resp.Diagnostics, "Updating the listener", err)
			return
		}
		if l := findListener(&lb, func(l *client.Listener) bool { return l.ID == state.ID.ValueString() }); l != nil {
			plan.fromAPI(l)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	waitLB(ctx, c, state.lbPath(), &resp.Diagnostics)
}

func (r *listenerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state listenerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	deleteLBPart(ctx, r.client(), state.lbPath(), "/listeners/"+state.ID.ValueString(), "the listener", &resp.Diagnostics)
}

// -- tebibcloud_load_balancer_target -------------------------------------------------------------

type lbTargetResource struct{ base }

type lbTargetModel struct {
	ID             types.String   `tfsdk:"id"`
	ProjectID      types.String   `tfsdk:"project_id"`
	LoadBalancerID types.String   `tfsdk:"load_balancer_id"`
	TargetGroupID  types.String   `tfsdk:"target_group_id"`
	VMID           types.String   `tfsdk:"vm_id"`
	AppID          types.String   `tfsdk:"app_id"`
	Port           types.Int64    `tfsdk:"port"`
	EffectivePort  types.Int64    `tfsdk:"effective_port"`
	Health         types.String   `tfsdk:"health"`
	HealthReason   types.String   `tfsdk:"health_reason"`
	Timeouts       timeouts.Value `tfsdk:"timeouts"`
}

func newLBTargetResource() resource.Resource { return &lbTargetResource{} }

func (r *lbTargetResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_load_balancer_target"
}

func (r *lbTargetResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A VM or an app in a load balancer's target group. It must be in the load " +
			"balancer's VPC. For a VM, its security groups must let the load balancer reach the port. " +
			"An app takes the traffic on its web process (its web port by default; only its web and health ports are open, so `port` and the group's health check port must be one of them). " +
			"Give exactly one of `vm_id` or `app_id`. Any change replaces the target.",
		Attributes: map[string]schema.Attribute{
			"id":               idAttr("Target ID (`lbt-...`)."),
			"project_id":       projectIDAttr(),
			"load_balancer_id": replaceString("Load balancer ID (`lb-...`).", true),
			"target_group_id":  replaceString("Target group ID (`lbtg-...`).", true),
			"vm_id":            targetRef("VM ID (`vm-...`). Exactly one of `vm_id` or `app_id`.", "app_id"),
			"app_id":           targetRef("App ID (`app-...`). Exactly one of `vm_id` or `app_id`.", "vm_id"),
			"port": schema.Int64Attribute{
				Optional: true, MarkdownDescription: "Port on the VM (1-65535). Default: the target group's port (for an app, its web process's port, which must be its web or health port).",
				Validators:    []validator.Int64{int64validator.Between(1, 65535)},
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"effective_port": volatileInt("The port traffic goes to."),
			"health":         volatileString("`healthy`, `unhealthy`, `initial`, `unused` (no listener forwards to the group) or `unavailable`."),
			"health_reason":  volatileString("Why it isn't healthy."),
		},
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Delete: true}),
		},
	}
}

func (r *lbTargetResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.configure(req.ProviderData, &resp.Diagnostics)
}

// ImportState accepts [<project_id>/]<load_balancer_id>/<target_group_id>/<target_id>.
func (r *lbTargetResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	project, parts := splitLBImport(req.ID, 3, "<load_balancer_id>/<target_group_id>/<target_id>", &resp.Diagnostics)
	if parts == nil {
		return
	}
	if project != "" {
		resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("project_id"), project)...)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("load_balancer_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("target_group_id"), parts[1])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[2])...)
}

func (m *lbTargetModel) lbPath() string {
	return lbPath(m.ProjectID.ValueString(), m.LoadBalancerID.ValueString())
}

func (m *lbTargetModel) groupPath() string {
	return m.lbPath() + "/target-groups/" + m.TargetGroupID.ValueString()
}

func (m *lbTargetModel) fromAPI(t *client.LBTarget) {
	m.ID = types.StringValue(t.ID)
	m.VMID = optString(t.VMID)
	m.AppID = optString(t.AppID)
	m.Port = optInt(t.Port)
	m.EffectivePort = types.Int64Value(t.EffectivePort)
	m.Health = types.StringValue(t.Health)
	m.HealthReason = types.StringValue(t.HealthReason)
}

func findTarget(lb *client.LoadBalancer, groupID string, match func(*client.LBTarget) bool) *client.LBTarget {
	g := findGroup(lb, func(g *client.TargetGroup) bool { return g.ID == groupID })
	if g == nil {
		return nil
	}
	for i := range g.Targets {
		if match(&g.Targets[i]) {
			return &g.Targets[i]
		}
	}
	return nil
}

func (r *lbTargetResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan lbTargetModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	plan.ProjectID = types.StringValue(r.projectID(plan.ProjectID, &resp.Diagnostics))
	d, ds := plan.Timeouts.Create(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	if resp.Diagnostics.HasError() {
		return
	}
	c := r.client()
	var lb client.LoadBalancer
	body := client.TargetIn{VMID: strPtr(plan.VMID), AppID: strPtr(plan.AppID), Port: int64Ptr(plan.Port)}
	if err := c.Post(ctx, plan.groupPath()+"/targets", body, &lb); err != nil {
		apiError(&resp.Diagnostics, "Adding the target", err)
		return
	}
	match := func(t *client.LBTarget) bool {
		return ptrEq(t.VMID, strPtr(plan.VMID)) && ptrEq(t.AppID, strPtr(plan.AppID)) && ((t.Port == nil && plan.Port.IsNull()) ||
			(t.Port != nil && !plan.Port.IsNull() && *t.Port == plan.Port.ValueInt64()))
	}
	t := findTarget(&lb, plan.TargetGroupID.ValueString(), match)
	if t == nil {
		resp.Diagnostics.AddError("Adding the target",
			"The API accepted the target but its answer doesn't list it. Import it with its ID.")
		return
	}
	plan.fromAPI(t)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if settled := waitLB(ctx, c, plan.lbPath(), &resp.Diagnostics); settled != nil {
		if t := findTarget(settled, plan.TargetGroupID.ValueString(), func(t *client.LBTarget) bool { return t.ID == plan.ID.ValueString() }); t != nil {
			plan.fromAPI(t)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		}
	}
}

func (r *lbTargetResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state lbTargetModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	state.ProjectID = types.StringValue(r.projectID(state.ProjectID, &resp.Diagnostics))
	if resp.Diagnostics.HasError() {
		return
	}
	lb, ok := getLB(ctx, r.client(), state.lbPath(), &resp.Diagnostics)
	if !ok {
		return
	}
	var t *client.LBTarget
	if lb != nil {
		t = findTarget(lb, state.TargetGroupID.ValueString(), func(t *client.LBTarget) bool { return t.ID == state.ID.ValueString() })
	}
	if t == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	state.fromAPI(t)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *lbTargetResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddWarning("Nothing to update", "Load balancer targets change by replacement.")
}

func (r *lbTargetResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state lbTargetModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, ds := state.Timeouts.Delete(ctx, 10*time.Minute)
	ctx, cancel := withTimeout(ctx, d, ds, &resp.Diagnostics)
	defer cancel()
	deleteLBPart(ctx, r.client(), state.lbPath(), "/target-groups/"+state.TargetGroupID.ValueString()+"/targets/"+state.ID.ValueString(), "the target", &resp.Diagnostics)
}

// targetRef is the vm_id or app_id of a load balancer target: exactly one is set.
func targetRef(desc, other string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional: true, MarkdownDescription: desc,
		PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
		Validators: []validator.String{
			stringvalidator.ExactlyOneOf(path.MatchRoot(other)),
		},
	}
}

func ptrEq(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
