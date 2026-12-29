// Copyright (c) HashiCorp, Inc.
// Copyright (c) 2025 Beijing Volcano Engine Technology Co., Ltd.
// SPDX-License-Identifier: MPL-2.0
// This file has been modified by Beijing Volcano Engine Technology Co., Ltd. on 2025

package generic

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	hclog "github.com/hashicorp/go-hclog"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/mattbaird/jsonpatch"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/cloudcontrol"
	ccdiag "github.com/volcengine/terraform-provider-volcenginecc/internal/errs/diag"
	tfcloudcontrol "github.com/volcengine/terraform-provider-volcenginecc/internal/service/cloudcontrol"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/tfresource"
	"github.com/volcengine/terraform-provider-volcenginecc/internal/util"
)

// ResourceOptionsFunc is a type alias for a resource type functional option.
type ResourceOptionsFunc func(*genericResource) error

// resourceWithAttributeNameMap is a helper function to construct functional options
// that set a resource type's attribute name maps.
// If multiple resourceWithAttributeNameMap calls are made, the last call overrides
// the previous calls' values.
func resourceWithAttributeNameMap(v map[string]string) ResourceOptionsFunc {
	return func(o *genericResource) error {
		if _, ok := v["id"]; !ok {
			// Synthesize a mapping for the reserved top-level "id" attribute.
			v["id"] = "ID"
		}

		ccToTfNameMapping := make(map[string]string, len(v))

		for tfName, ccName := range v {
			_, ok := ccToTfNameMapping[ccName]
			if ok {
				return fmt.Errorf("duplicate attribute name mapping for CloudControl property %s", ccName)
			}
			ccToTfNameMapping[ccName] = tfName
		}

		o.tfToCcNameMap = v
		o.ccToTfNameMap = ccToTfNameMapping

		return nil
	}
}

// resourceWithCloudControlTypeName is a helper function to construct functional options
// that set a resource type's Cloud Control type name.
// If multiple resourceWithCloudControlTypeName calls are made, the last call overrides
// the previous calls' values.
func resourceWithCloudControlTypeName(v string) ResourceOptionsFunc {
	return func(o *genericResource) error {
		o.ccTypeName = v

		return nil
	}
}

// resourceWithTerraformSchema is a helper function to construct functional options
// that set a resource type's Terraform schema.
// If multiple resourceWithTerraformSchema calls are made, the last call overrides
// the previous calls' values.
func resourceWithTerraformSchema(v schema.Schema) ResourceOptionsFunc {
	return func(o *genericResource) error {
		o.tfSchema = v

		return nil
	}
}

// resourceWithTerraformTypeName is a helper function to construct functional options
// that set a resource type's Terraform type name.
// If multiple resourceWithTerraformTypeName calls are made, the last call overrides
// the previous calls' values.
func resourceWithTerraformTypeName(v string) ResourceOptionsFunc {
	return func(o *genericResource) error {
		o.tfTypeName = v

		return nil
	}
}

// resourceIsImmutableType is a helper function to construct functional options
// that set a resource type's immutability flag.
// If multiple resourceIsImmutableType calls are made, the last call overrides
// the previous calls' values.
func resourceIsImmutableType(v bool) ResourceOptionsFunc {
	return func(o *genericResource) error {
		o.isImmutableType = v

		return nil
	}
}

// resourceWithWriteOnlyPropertyPaths is a helper function to construct functional options
// that set a resource type's write-only property paths (JSON Pointer).
// If multiple resourceWithWriteOnlyPropertyPaths calls are made, the last call overrides
// the previous calls' values.
func resourceWithWriteOnlyPropertyPaths(v []string) ResourceOptionsFunc {
	return func(o *genericResource) error {
		writeOnlyAttributePaths := make([]*path.Path, 0)
		writeOnlyPropertyPaths := make([]string, 0)

		for _, writeOnlyPropertyPath := range v {
			attributePropertyPath := strings.ReplaceAll(writeOnlyPropertyPath, "/*/", "/")
			attributePropertyPath = strings.TrimSuffix(attributePropertyPath, "/*")
			writeOnlyAttributePath, err := o.propertyPathToAttributePath(attributePropertyPath)

			if err != nil {
				// return fmt.Errorf("creating write-only attribute path (%s): %w", writeOnlyPropertyPath, err)
				continue
			}

			writeOnlyPropertyPaths = append(writeOnlyPropertyPaths, writeOnlyPropertyPath)
			writeOnlyAttributePaths = append(writeOnlyAttributePaths, writeOnlyAttributePath)
		}

		o.writeOnlyPropertyPaths = writeOnlyPropertyPaths
		o.writeOnlyAttributePaths = writeOnlyAttributePaths

		return nil
	}
}

// resourceWithReadOnlyPropertyPaths is a helper function to construct functional options
// that set a resource type's read-only property paths (JSON Pointer).
// If multiple resourceWithWriteOnlyPropertyPaths calls are made, the last call overrides
// the previous calls' values.
func resourceWithReadOnlyPropertyPaths(v []string) ResourceOptionsFunc {
	return func(o *genericResource) error {
		readOnlyAttributePaths := make([]*path.Path, 0)

		for _, readOnlyPath := range v {
			readOnlyPath = strings.ReplaceAll(readOnlyPath, "/*/", "/")
			readOnlyPath = strings.TrimSuffix(readOnlyPath, "/*")

			readOnlyAttributePath, err := o.propertyPathToAttributePath(readOnlyPath)

			if err != nil {
				// return fmt.Errorf("creating write-only attribute path (%s): %w", writeOnlyPropertyPath, err)
				continue
			}

			readOnlyAttributePaths = append(readOnlyAttributePaths, readOnlyAttributePath)
		}

		o.readOnlyAttributePaths = readOnlyAttributePaths

		return nil
	}
}

// resourceWithCreateOnlyPropertyPaths is a helper function to construct functional options
// that set a resource type's create-only property paths (JSON Pointer).
// If multiple resourceWithWriteOnlyPropertyPaths calls are made, the last call overrides
// the previous calls' values.
func resourceWithCreateOnlyPropertyPaths(v []string) ResourceOptionsFunc {
	return func(o *genericResource) error {
		createOnlyAttributePaths := make([]*path.Path, 0)

		for _, createOnlyPath := range v {
			createOnlyPath = strings.ReplaceAll(createOnlyPath, "/*/", "/")
			createOnlyPath = strings.TrimSuffix(createOnlyPath, "/*")

			createOnlyAttributePath, err := o.propertyPathToAttributePath(createOnlyPath)

			if err != nil {
				// return fmt.Errorf("creating write-only attribute path (%s): %w", writeOnlyPropertyPath, err)
				continue
			}

			createOnlyAttributePaths = append(createOnlyAttributePaths, createOnlyAttributePath)
		}

		o.createOnlyAttributePaths = createOnlyAttributePaths

		return nil
	}
}

// resourceWithCollectionIdentities is a helper function to construct functional
// options that set unordered object collection identity metadata. If called
// multiple times, the last call replaces prior metadata so generated resource
// options have deterministic schema-derived behavior.
func resourceWithCollectionIdentities(v []CollectionIdentity) ResourceOptionsFunc {
	return func(o *genericResource) error {
		o.collectionIdentities = make([]CollectionIdentity, len(v))
		for index, identity := range v {
			o.collectionIdentities[index] = identity
			o.collectionIdentities[index].IdentifierPaths = append([]string(nil), identity.IdentifierPaths...)
		}

		return nil
	}
}

const (
	resourceMaxWaitTimeCreate = 120 * time.Minute
	resourceMaxWaitTimeUpdate = 120 * time.Minute
	resourceMaxWaitTimeDelete = 120 * time.Minute
)

// resourceWithCreateTimeoutInMinutes is a helper function to construct functional options
// that set a resource type's create timeout (in minutes).
// If multiple resourceWithCreateTimeoutInMinutes calls are made, the last call overrides
// the previous calls' values.
func resourceWithCreateTimeoutInMinutes(v int) ResourceOptionsFunc {
	return func(o *genericResource) error {
		if v > 0 {
			o.createTimeout = time.Duration(v) * time.Minute
		} else {
			o.createTimeout = resourceMaxWaitTimeCreate
		}

		return nil
	}
}

// resourceWithUpdateTimeoutInMinutes is a helper function to construct functional options
// that set a resource type's update timeout (in minutes).
// If multiple resourceWithUpdateTimeoutInMinutes calls are made, the last call overrides
// the previous calls' values.
func resourceWithUpdateTimeoutInMinutes(v int) ResourceOptionsFunc {
	return func(o *genericResource) error {
		if v > 0 {
			o.updateTimeout = time.Duration(v) * time.Minute
		} else {
			o.updateTimeout = resourceMaxWaitTimeUpdate
		}

		return nil
	}
}

// resourceWithDeleteTimeoutInMinutes is a helper function to construct functional options
// that set a resource type's delete timeout (in minutes).
// If multiple resourceWithDeleteTimeoutInMinutes calls are made, the last call overrides
// the previous calls' values.
func resourceWithDeleteTimeoutInMinutes(v int) ResourceOptionsFunc {
	return func(o *genericResource) error {
		if v > 0 {
			o.deleteTimeout = time.Duration(v) * time.Minute
		} else {
			o.deleteTimeout = resourceMaxWaitTimeDelete
		}

		return nil
	}
}

// resourceWithConfigValidators is a helper function to construct functional options
// that set a resource type's config validators.
// If multiple resourceWithConfigValidators calls are made, the last call overrides
// the previous calls' values.
func resourceWithConfigValidators(vs ...resource.ConfigValidator) ResourceOptionsFunc {
	return func(o *genericResource) error {
		o.configValidators = vs

		return nil
	}
}

// ResourceOptions is a type alias for a slice of resource type functional options.
type ResourceOptions []ResourceOptionsFunc

// WithAttributeNameMap is a helper function to construct functional options
// that set a resource type's attribute name map, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithAttributeNameMap(v map[string]string) ResourceOptions {
	return append(opts, resourceWithAttributeNameMap(v))
}

// WithCloudControlTypeName is a helper function to construct functional options
// that set a resource type's Cloud Control type name, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithCloudControlTypeName(v string) ResourceOptions {
	return append(opts, resourceWithCloudControlTypeName(v))
}

// WithTerraformSchema is a helper function to construct functional options
// that set a resource type's Terraform schema, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithTerraformSchema(v schema.Schema) ResourceOptions {
	return append(opts, resourceWithTerraformSchema(v))
}

// WithTerraformTypeName is a helper function to construct functional options
// that set a resource type's Terraform type name, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithTerraformTypeName(v string) ResourceOptions {
	return append(opts, resourceWithTerraformTypeName(v))
}

// IsImmutableType is a helper function to construct functional options
// that set a resource type's Terraform immutability flag, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) IsImmutableType(v bool) ResourceOptions {
	return append(opts, resourceIsImmutableType(v))
}

// WithWriteOnlyPropertyPaths is a helper function to construct functional options
// that set a resource type's write-only property paths, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithWriteOnlyPropertyPaths(v []string) ResourceOptions {
	return append(opts, resourceWithWriteOnlyPropertyPaths(v))
}

// WithReadOnlyPropertyPaths is a helper function to construct functional options
// that set a resource type's read-only property paths, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithReadOnlyPropertyPaths(v []string) ResourceOptions {
	return append(opts, resourceWithReadOnlyPropertyPaths(v))
}

// WithCreateOnlyPropertyPaths is a helper function to construct functional options
// that set a resource type's read-only property paths, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithCreateOnlyPropertyPaths(v []string) ResourceOptions {
	return append(opts, resourceWithCreateOnlyPropertyPaths(v))
}

// WithCollectionIdentities appends the option that sets schema-derived unordered
// object collection identity metadata and returns the updated option list.
func (opts ResourceOptions) WithCollectionIdentities(v []CollectionIdentity) ResourceOptions {
	return append(opts, resourceWithCollectionIdentities(v))
}

// WithCreateTimeoutInMinutes is a helper function to construct functional options
// that set a resource type's create timeout, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithCreateTimeoutInMinutes(v int) ResourceOptions {
	return append(opts, resourceWithCreateTimeoutInMinutes(v))
}

// WithUpdateTimeoutInMinutes is a helper function to construct functional options
// that set a resource type's update timeout, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithUpdateTimeoutInMinutes(v int) ResourceOptions {
	return append(opts, resourceWithUpdateTimeoutInMinutes(v))
}

// WithDeleteTimeoutInMinutes is a helper function to construct functional options
// that set a resource type's delete timeout, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithDeleteTimeoutInMinutes(v int) ResourceOptions {
	return append(opts, resourceWithDeleteTimeoutInMinutes(v))
}

// WithConfigValidators is a helper function to construct functional options
// that set a resource type's config validators, append that function to the
// current slice of functional options and return the new slice of options.
// It is intended to be chained with other similar helper functions in a builder pattern.
func (opts ResourceOptions) WithConfigValidators(vs ...resource.ConfigValidator) ResourceOptions {
	return append(opts, resourceWithConfigValidators(vs...))
}

// NewResource returns a new Resource from the specified varidaic list of functional options.
// It's public as it's called from generated code.
func NewResource(_ context.Context, optFns ...ResourceOptionsFunc) (resource.Resource, error) {
	v := &genericResource{}

	for _, optFn := range optFns {
		err := optFn(v)

		if err != nil {
			return nil, err
		}
	}

	if v.ccTypeName == "" {
		return nil, fmt.Errorf("no Cloud Control type name specified")
	}
	if v.tfTypeName == "" {
		return nil, fmt.Errorf("no Terraform type name specified")
	}

	return v, nil
}

// Implements resource.Resource.
type genericResource struct {
	ccTypeName               string               // Cloud Control type name for the resource type
	tfSchema                 schema.Schema        // Terraform schema for the resource type
	tfTypeName               string               // Terraform type name for resource type
	tfToCcNameMap            map[string]string    // Map of Terraform attribute name to Cloud Control property name
	ccToTfNameMap            map[string]string    // Map of Cloud Control property name to Terraform attribute name
	isImmutableType          bool                 // Resources cannot be updated and must be recreated
	writeOnlyPropertyPaths   []string             // Cloud Control JSON Pointer paths to any write-only properties
	writeOnlyAttributePaths  []*path.Path         // Terraform attribute paths to any write-only attributes
	readOnlyAttributePaths   []*path.Path         // Paths to any read-only attributes
	createOnlyAttributePaths []*path.Path         // Paths to any create-only attributes
	collectionIdentities     []CollectionIdentity // Identity metadata for unordered object collections

	createTimeout    time.Duration              // Maximum wait time for resource creation
	updateTimeout    time.Duration              // Maximum wait time for resource update
	deleteTimeout    time.Duration              // Maximum wait time for resource deletion
	configValidators []resource.ConfigValidator // Required attributes validators
	provider         tfcloudcontrol.Provider
}

var _ resource.ResourceWithModifyPlan = (*genericResource)(nil)

var (
	// Path to the "id" attribute which uniquely (for a specific resource type) identifies the resource.
	// This attribute is required for acceptance testing.
	idAttributePath = path.Root("id")
)

func (r *genericResource) Metadata(_ context.Context, request resource.MetadataRequest, response *resource.MetadataResponse) {
	response.TypeName = r.tfTypeName
}

func (r *genericResource) Schema(_ context.Context, request resource.SchemaRequest, response *resource.SchemaResponse) {
	response.Schema = r.tfSchema
}

func (r *genericResource) Configure(_ context.Context, request resource.ConfigureRequest, response *resource.ConfigureResponse) { //nolint:unparam
	if v := request.ProviderData; v != nil {
		r.provider = v.(tfcloudcontrol.Provider)
	}
}

// ModifyPlan reconciles unknown computed values in identity-bearing collections
// with prior values, then applies canonical identity order where identifiers are
// known. It never pairs unsafe identities or falls back to indexes.
func (r *genericResource) ModifyPlan(ctx context.Context, request resource.ModifyPlanRequest, response *resource.ModifyPlanResponse) {
	response.Plan = request.Plan

	if request.Plan.Raw.IsNull() || !request.Plan.Raw.IsKnown() {
		return
	}

	plan := request.Plan.Raw
	if r.ccTypeName == volcengineVKENodePoolType {
		normalized, err := normalizeVKENodePoolDesiredReplicasPlan(request.State.Raw, plan)
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize VKE NodePool plan", err.Error())
			return
		}
		normalized, err = normalizeVKENodePoolSecurityGroupIDsPlan(request.State.Raw, normalized)
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize VKE NodePool plan", err.Error())
			return
		}
		plan = normalized
		response.Plan.Raw = plan
	}
	if r.ccTypeName == volcengineTOSBucketType {
		normalized, err := normalizeTOSBucketPolicyPlan(request.State.Raw, plan)
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize TOS Bucket policy plan", err.Error())
			return
		}
		normalized, err = restoreTOSBucketLifecycleConfig(request.Config.Raw, normalized)
		if err == nil {
			normalized, err = normalizeTOSBucketLifecyclePlan(request.State.Raw, normalized)
		}
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize TOS Bucket lifecycle plan", err.Error())
			return
		}
		normalized, err = normalizeTOSBucketACLPlan(request.State.Raw, normalized)
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize TOS Bucket ACL plan", err.Error())
			return
		}
		plan = normalized
		response.Plan.Raw = plan
	}
	if r.ccTypeName == volcenginePrivateLinkEndpointServiceType {
		normalized, err := normalizePrivateLinkEndpointServiceZoneIDsPlan(request.State.Raw, plan)
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize PrivateLink EndpointService zone IDs plan", err.Error())
			return
		}
		plan = normalized
		response.Plan.Raw = plan
	}
	if r.ccTypeName == volcenginePrivateLinkVpcEndpointType {
		normalized, err := normalizePrivateLinkVpcEndpointZonesPlan(request.Config.Raw, request.State.Raw, plan)
		if err != nil {
			response.Diagnostics.AddError("Unable to normalize PrivateLink VpcEndpoint zones plan", err.Error())
			return
		}
		plan = normalized
		response.Plan.Raw = plan
	}

	if len(r.collectionIdentities) == 0 {
		return
	}

	if !request.State.Raw.IsNull() && request.State.Raw.IsKnown() {
		var err error
		plan, err = r.mergeIdentityCollectionPlans(request.Config.Raw, request.State.Raw, plan)
		if err != nil {
			response.Diagnostics.AddError("Unable to merge unordered collection plan", err.Error())
			return
		}
	}

	response.Plan.Raw = r.canonicalizeIdentityCollectionPlan(plan)
}

func (r *genericResource) Create(ctx context.Context, request resource.CreateRequest, response *resource.CreateResponse) {
	ctx = r.bootstrapContext(ctx)

	traceEntry(ctx, "Resource.Create")

	cloudControlClient := r.provider.CloudControlAPIClient(ctx)

	tflog.Debug(ctx, "Resource.Create plan received", map[string]interface{}{
		"attribute_count": len(r.tfSchema.Attributes),
	})

	translator := toCloudControl{tfToCfNameMap: r.tfToCcNameMap}
	desiredState, err := translator.AsString(ctx, request.Plan.Schema, request.Plan.Raw)

	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Plan", err))

		return
	}

	targetState := make(map[string]any)
	err = json.Unmarshal([]byte(desiredState), &targetState)
	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Plan", err))
		return
	}
	// The framework-only primary identifier is populated for Read/Delete but is
	// not a Cloud Control create property.
	delete(targetState, "ID")
	createOp := tfcloudcontrol.Operation{
		Kind:        tfcloudcontrol.OperationCreate,
		TypeName:    r.ccTypeName,
		Region:      r.provider.Region(ctx),
		TargetState: &targetState,
		StableToken: tfcloudcontrol.CreateOperationToken(r.ccTypeName, r.provider.CreateIdentity(ctx)),
		Timeout:     r.createTimeout,
	}
	var result *tfcloudcontrol.Result
	if r.ccTypeName == volcengineVKENodePoolType {
		result, err = createVKENodePoolWithConflictDiagnostic(ctx, cloudControlClient, createOp)
	} else {
		result, err = tfcloudcontrol.Run(ctx, cloudControlClient, createOp)
	}
	if err != nil {
		response.Diagnostics.Append(ServiceOperationErrorDiag("Cloud Control API", "CreateResource", err))
		return
	}
	event := result.Event
	if event == nil || event.Identifier == nil || *event.Identifier == "" {
		response.Diagnostics.AddError("Cloud Control API CreateResource", "successful response did not include a resource identifier")
		return
	}
	id := *event.Identifier

	if id != "" {
		if err := r.setId(ctx, id, &response.State); err != nil {
			response.Diagnostics.Append(ResourceIdentifierNotSetDiag(err))
			return
		}
	}

	// Produce a wholly-known new State by determining the final values for any attributes left unknown in the planned state.
	response.State.Raw = request.Plan.Raw

	// Set the "id" attribute.
	if err = r.setId(ctx, id, &response.State); err != nil {
		response.Diagnostics.Append(ResourceIdentifierNotSetDiag(err))
		return
	}

	response.Diagnostics.Append(r.populateUnknownValues(ctx, id, &response.State)...)
	if response.Diagnostics.HasError() {
		return
	}

	traceExit(ctx, "Resource.Create")
}

func (r *genericResource) Read(ctx context.Context, request resource.ReadRequest, response *resource.ReadResponse) {

	ctx = r.bootstrapContext(ctx)

	traceEntry(ctx, "Resource.Read")

	client := r.provider.CloudControlAPIClient(ctx)

	currentState := &request.State
	id, err := r.getId(ctx, currentState)

	if err != nil {
		response.Diagnostics.Append(ResourceIdentifierNotFoundDiag(err))

		return
	}

	description, err := r.describe(ctx, client, id)

	if tfresource.NotFound(err) {
		response.Diagnostics.Append(ResourceNotFoundWarningDiag(err))
		response.State.RemoveResource(ctx)

		return
	}

	if err != nil {
		response.Diagnostics.Append(ServiceOperationErrorDiag("Cloud Control API", "GetResource", err))

		return
	}
	tflog.Debug(ctx, "Cloud Control API GetResource", map[string]interface{}{
		"identifier": util.ToString(description.ResourceDescription.Identifier),
	})
	translator := toTerraform{cfToTfNameMap: r.ccToTfNameMap}
	schema := currentState.Schema
	properties, err := r.normalizeCloudControlProperties(util.ToString(description.ResourceDescription.Properties))
	if err != nil {
		response.Diagnostics.AddError(
			"Creation Of Terraform State Unsuccessful",
			fmt.Sprintf("Unable to normalize Cloud Control API Properties. This is typically an error with the Terraform provider implementation. Original Error: %s", err.Error()),
		)

		return
	}
	val, err := translator.FromString(ctx, schema, properties)

	if err != nil {
		response.Diagnostics.AddError(
			"Creation Of Terraform State Unsuccessful",
			fmt.Sprintf("Unable to create a Terraform State value from Cloud Control API Properties. This is typically an error with the Terraform provider implementation. Original Error: %s", err.Error()),
		)

		return
	}
	if len(r.collectionIdentities) > 0 {
		val, err = r.canonicalizeIdentityCollectionState(val)
		if err != nil {
			response.Diagnostics.AddError(
				"Unable to canonicalize unordered collection state",
				fmt.Sprintf("Unable to sort Cloud Control API readback by collection identity. Original Error: %s", err.Error()),
			)

			return
		}
	}

	response.State = tfsdk.State{
		Schema: schema,
		Raw:    val,
	}

	if len(r.collectionIdentities) > 0 && len(r.writeOnlyPropertyPaths) > 0 {
		response.State.Raw, err = r.restoreIdentityCollectionWriteOnlyValues(request.State.Raw, response.State.Raw)
		if err != nil {
			response.Diagnostics.AddError(
				"Unable to restore unordered collection write-only values",
				fmt.Sprintf("Unable to restore write-only values by collection identity. Original Error: %s", err.Error()),
			)

			return
		}
	}

	// Copy over concrete write-only values outside identity-bearing collections.
	// Null write-only children are skipped so omitted optional nested parents remain null after readback.
	for index, path := range r.writeOnlyAttributePaths {
		if index < len(r.writeOnlyPropertyPaths) && r.writeOnlyPathBelongsToIdentityCollection(r.writeOnlyPropertyPaths[index]) {
			continue
		}
		response.Diagnostics.Append(copyKnownStateValueAtPath(ctx, &response.State, &request.State, *path)...)
		if response.Diagnostics.HasError() {
			return
		}
	}

	// Set the "id" attribute.
	if err := r.setId(ctx, id, &response.State); err != nil {
		response.Diagnostics.Append(ResourceIdentifierNotSetDiag(err))

		return
	}

	traceExit(ctx, "Resource.Read")
}

func (r *genericResource) Update(ctx context.Context, request resource.UpdateRequest, response *resource.UpdateResponse) {
	ctx = r.bootstrapContext(ctx)

	traceEntry(ctx, "Resource.Update")

	cloudControlClient := r.provider.CloudControlAPIClient(ctx)

	currentState := &request.State
	id, err := r.getId(ctx, currentState)

	if err != nil {
		response.Diagnostics.Append(ResourceIdentifierNotFoundDiag(err))

		return
	}

	// Write-only attributes (e.g. passwords) are never returned by the API, so they need special
	// handling during Update to generate correct patch documents:
	// 1. If the write-only attribute value has NOT changed (plan == current state), set it to nil
	//    in planRaw so the patch document won't include a redundant update for it.
	// 2. If the value HAS changed but the attribute is also create-only, set it to nil because
	//    create-only attributes cannot be modified after resource creation.
	// 3. If the value HAS changed and the attribute is NOT create-only, keep the plan value so
	//    the patch document will include the update.
	currentStateRaw := currentState.Raw
	planRaw := request.Plan.Raw
	copyPlan := planRaw.Copy()

	if len(r.writeOnlyAttributePaths) > 0 {
		// Transform planRaw: for each write-only attribute, decide whether to include it in the patch.
		planRaw, err = tftypes.Transform(planRaw, func(tfPath *tftypes.AttributePath, val tftypes.Value) (tftypes.Value, error) {
			// Skip the root object itself.
			if len(tfPath.Steps()) < 1 {
				return val, nil
			}

			path, diags := attributePath(ctx, tfPath, request.Plan.Schema)
			if diags.HasError() {
				return val, ccdiag.DiagnosticsError(diags)
			}

			for _, woPath := range r.writeOnlyAttributePaths {
				if woPath.Equal(path) {
					// Case 1: Value unchanged — set to nil to exclude from patch.
					var currentValue attr.Value
					getCurrentDiags := currentState.GetAttribute(context.Background(), path, &currentValue)
					if !getCurrentDiags.HasError() {
						tfCurVal, tfErr := currentValue.ToTerraformValue(context.Background())
						if tfErr == nil {
							if val.Equal(tfCurVal) {
								return tftypes.NewValue(val.Type(), nil), nil
							}
						}
					}
					// Case 2 & 3: Value changed — check if it's also a create-only attribute.
					createOnly := false
					for _, createOnlyPath := range r.createOnlyAttributePaths {
						if createOnlyPath.Equal(path) {
							createOnly = true
							break
						}
					}
					if createOnly {
						// Case 2: Create-only — cannot update after creation, set to nil.
						return tftypes.NewValue(val.Type(), nil), nil
					} else {
						// Case 3: Updatable — keep the new value for the patch.
						return val, nil
					}
				}

			}
			// Not a write-only attribute — keep original value.
			return val, nil
		})
		if err != nil {
			response.Diagnostics.Append(DesiredStateErrorDiag("Prior State", err))
			return
		}

		currentStateRaw, err = tftypes.Transform(currentStateRaw, func(tfPath *tftypes.AttributePath, val tftypes.Value) (tftypes.Value, error) {
			if len(tfPath.Steps()) < 1 {
				return val, nil
			}

			path, diags := attributePath(ctx, tfPath, currentState.Schema)
			if diags.HasError() {
				return val, ccdiag.DiagnosticsError(diags)
			}

			for _, woPath := range r.writeOnlyAttributePaths {
				if woPath.Equal(path) {
					return tftypes.NewValue(val.Type(), nil), nil
				}
			}

			return val, nil
		})
		if err != nil {
			response.Diagnostics.Append(DesiredStateErrorDiag("Prior State", err))

			return
		}
	}
	translator := toCloudControl{tfToCfNameMap: r.tfToCcNameMap}
	currentDesiredState, err := translator.AsString(ctx, currentState.Schema, currentStateRaw)

	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Prior State", err))

		return
	}

	plannedDesiredState, err := translator.AsString(ctx, request.Plan.Schema, planRaw)

	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Plan", err))
		return
	}

	// Build indexed patches against the live set order, including system tags.
	description, err := r.describeWithSysTag(ctx, cloudControlClient, id)

	if tfresource.NotFound(err) {
		response.Diagnostics.Append(ResourceNotFoundAfterWriteDiag(err))
		return
	}
	if err != nil {
		response.Diagnostics.Append(ServiceOperationErrorDiag("Cloud Control API", "GetResource", err))
		return
	}

	if description == nil {
		response.Diagnostics.Append(ServiceOperationEmptyResultDiag("Cloud Control API", "GetResource"))
		return
	}
	tflog.Debug(ctx, "Cloud Control API GetResource", map[string]interface{}{
		"identifier": util.ToString(description.ResourceDescription.Identifier),
	})
	remoteDesiredState, err := r.normalizeCloudControlProperties(util.ToString(description.ResourceDescription.Properties))
	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Merge State", err))
		return
	}
	currentDesiredState, err = mergeLocalWithRemoteForSets(currentDesiredState, remoteDesiredState, r.tfSchema.Attributes, r.ccToTfNameMap)
	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Merge State", err))
		return
	}

	currentDesiredState, plannedDesiredState, err = r.normalizeUpdateStates(id, currentDesiredState, plannedDesiredState)
	if err != nil {
		response.Diagnostics.AddError("Creation Of JSON Patch Unsuccessful", err.Error())
		return
	}

	var patchDoc string
	if r.ccTypeName == volcenginePrivateLinkVpcEndpointType {
		patchDoc, err = patchPrivateLinkVpcEndpointDocument(currentDesiredState, plannedDesiredState, planRaw)
	} else {
		patchDoc, err = patchDocument(currentDesiredState, plannedDesiredState)
	}

	if err != nil {
		response.Diagnostics.AddError(
			"Creation Of JSON Patch Unsuccessful",
			fmt.Sprintf("Unable to create a JSON Patch for resource update. This is typically an error with the Terraform provider implementation. Original Error: %s", err.Error()),
		)

		return
	}

	PatchDocumentArray := make([]any, 0)
	err = json.Unmarshal([]byte(patchDoc), &PatchDocumentArray)
	if err != nil {
		response.Diagnostics.Append(DesiredStateErrorDiag("Plan", err))
		return
	}
	tflog.Debug(ctx, "Cloud Control API PatchDocument prepared", map[string]interface{}{
		"operation_count": len(PatchDocumentArray),
	})
	if len(PatchDocumentArray) == 0 {
		r.finalizeUpdateState(ctx, id, copyPlan, response)
		return
	}
	tokenCurrent, err := r.stripComputedOnlyFields(currentDesiredState)
	if err != nil {
		response.Diagnostics.AddError("Creation Of JSON Patch Unsuccessful", err.Error())
		return
	}
	tokenPlanned, err := r.stripComputedOnlyFields(plannedDesiredState)
	if err != nil {
		response.Diagnostics.AddError("Creation Of JSON Patch Unsuccessful", err.Error())
		return
	}
	op := tfcloudcontrol.Operation{
		Kind:          tfcloudcontrol.OperationUpdate,
		TypeName:      r.ccTypeName,
		Region:        r.provider.Region(ctx),
		Identifier:    id,
		PatchDocument: PatchDocumentArray,
		StableToken:   tfcloudcontrol.UpdateOperationToken(r.ccTypeName, id, tokenCurrent, tokenPlanned),
		Timeout:       r.updateTimeout,
	}
	res, err := tfcloudcontrol.Run(ctx, cloudControlClient, op)
	if err == nil && res.Replayed {
		err = r.handleReplayedUpdate(ctx, cloudControlClient, op, currentDesiredState, plannedDesiredState, planRaw)
	}
	if err != nil {
		if tfresource.NotFound(err) {
			response.Diagnostics.Append(ResourceNotFoundAfterWriteDiag(err))
			return
		}
		response.Diagnostics.Append(ServiceOperationErrorDiag("Cloud Control API", "UpdateResource", err))
		return
	}
	//
	//if len(r.writeOnlyAttributePaths) > 0 {
	//	planRaw, err = tftypes.Transform(planRaw, func(tfPath *tftypes.AttributePath, val tftypes.Value) (tftypes.Value, error) {
	//		if len(tfPath.Steps()) < 1 {
	//			return val, nil
	//		}
	//
	//		path, diags := attributePath(ctx, tfPath, request.Plan.Schema)
	//		if diags.HasError() {
	//			return val, ccdiag.DiagnosticsError(diags)
	//		}
	//
	//		for _, woPath := range r.writeOnlyAttributePaths {
	//			if woPath.Equal(path) {
	//				return tftypes.NewValue(val.Type(), nil), nil
	//			}
	//		}
	//		return val, nil
	//	})
	//	if err != nil {
	//		response.Diagnostics.Append(DesiredStateErrorDiag("Prior State", err))
	//		return
	//	}
	//}

	r.finalizeUpdateState(ctx, id, copyPlan, response)
}

// Use the same normalization for patch generation and replay verification.
func (r *genericResource) normalizeUpdateStates(id, current, planned string) (string, string, error) {
	current, err := translateForUpdate(current, id, r.tfSchema.Attributes, r.ccToTfNameMap)
	if err != nil {
		return "", "", fmt.Errorf("translating current state: %w", err)
	}
	planned, err = translateForUpdate(planned, id, r.tfSchema.Attributes, r.ccToTfNameMap)
	if err != nil {
		return "", "", fmt.Errorf("translating planned state: %w", err)
	}
	planned, err = MergeSystemTags(current, planned)
	if err != nil {
		return "", "", err
	}

	switch r.ccTypeName {
	case volcengineVKENodePoolType:
		current, planned, _, err = suppressVKENodePoolDesiredReplicas(current, planned)
		if err != nil {
			return "", "", fmt.Errorf("normalizing NodePool desired replicas: %w", err)
		}
		current, planned, _, err = suppressVKENodePoolInjectedSecurityGroups(current, planned)
	case volcengineTOSBucketType:
		current, planned, _, err = suppressTOSBucketInjectedPolicy(current, planned)
		if err != nil {
			return "", "", fmt.Errorf("normalizing TOS Bucket policy: %w", err)
		}
		current, planned, _, err = suppressTOSBucketEmptyLifecyclePrefix(current, planned)
		if err != nil {
			return "", "", fmt.Errorf("normalizing TOS Bucket lifecycle: %w", err)
		}
		current, planned, _, err = suppressTOSBucketInjectedACL(current, planned)
	case volcenginePrivateLinkEndpointServiceType:
		current, planned, _, err = suppressPrivateLinkEndpointServiceZoneIDs(current, planned)
	case volcenginePrivateLinkVpcEndpointType:
		current, planned, _, err = alignPrivateLinkVpcEndpointZones(current, planned)
	}
	if err != nil {
		return "", "", fmt.Errorf("normalizing %s update: %w", r.ccTypeName, err)
	}
	if len(r.collectionIdentities) > 0 {
		// CCAPI must use the same identity order for index-based patches.
		return canonicalizeIdentityCollections(current, planned, r.collectionIdentities)
	}
	return current, planned, nil
}

// A lost response can replay a successful indexed remove. Only reapply the
// patch if a fresh read confirms that the original baseline still holds.
func (r *genericResource) handleReplayedUpdate(ctx context.Context, client *cloudcontrol.CloudControl, op tfcloudcontrol.Operation, current, planned string, planRaw tftypes.Value) error {
	description, err := r.describeWithSysTag(ctx, client, op.Identifier)
	if err != nil {
		return fmt.Errorf("checking replayed update with GetResource: %w", err)
	}
	if description == nil || description.ResourceDescription == nil {
		return fmt.Errorf("checking replayed update with GetResource: empty response for %s %q", op.TypeName, op.Identifier)
	}
	remote, err := r.normalizeCloudControlProperties(util.ToString(description.ResourceDescription.Properties))
	if err != nil {
		return err
	}
	projected, err := projectUpdateComparisonState(remote, current, planned)
	if err != nil {
		return err
	}
	remote, target, err := r.normalizeUpdateStates(op.Identifier, projected, planned)
	if err != nil {
		return err
	}
	cmpRemote, err := r.stripReplayComparisonFields(remote)
	if err != nil {
		return err
	}
	cmpTarget, err := r.stripReplayComparisonFields(target)
	if err != nil {
		return err
	}
	cmpCurrent, err := r.stripReplayComparisonFields(current)
	if err != nil {
		return err
	}
	cmpRemoteForTarget := cmpRemote
	if r.ccTypeName == volcenginePrivateLinkVpcEndpointType {
		cmpRemoteForTarget, err = stripPrivateLinkVpcEndpointUnknownZoneFields(cmpRemote, cmpTarget, planRaw)
		if err != nil {
			return err
		}
	}
	if cmpRemoteForTarget == cmpTarget {
		return nil
	}
	if cmpRemote != cmpCurrent {
		return fmt.Errorf("replayed update for %s %q found live state different from both the baseline and the plan. Refresh state and replan before retrying", op.TypeName, op.Identifier)
	}

	op.StableToken = tfcloudcontrol.AttemptToken(op.StableToken)
	_, err = tfcloudcontrol.Run(ctx, client, op)
	return err
}

// Strip schema-declared read-only (Computed && !Optional && !Required)
// attributes recursively so volatile fields (e.g. UpdateTime, nested status)
// do not churn update tokens or cause false drift during replay verification.
func (r *genericResource) stripComputedOnlyFields(doc string) (string, error) {
	if len(r.tfSchema.Attributes) == 0 || len(r.ccToTfNameMap) == 0 {
		return doc, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		return "", err
	}
	if !stripComputedOnlyFromMap(m, r.tfSchema.Attributes, r.ccToTfNameMap) {
		return doc, nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Strip both read-only and write-only attributes for live GetResource replay
// comparison (GetResource never returns write-only properties).
func (r *genericResource) stripReplayComparisonFields(doc string) (string, error) {
	stripped, err := r.stripComputedOnlyFields(doc)
	if err != nil || len(r.writeOnlyPropertyPaths) == 0 {
		return stripped, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(stripped), &m); err != nil {
		return "", err
	}
	for _, p := range r.writeOnlyPropertyPaths {
		trimmed := strings.TrimPrefix(strings.TrimPrefix(p, "/properties/"), "/")
		if trimmed != "" {
			deletePropertyPath(m, strings.Split(trimmed, "/"))
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func stripComputedOnlyFromMap(m map[string]any, attrs map[string]schema.Attribute, ccToTf map[string]string) bool {
	changed := false
	for ccKey, val := range m {
		tfName, ok := ccToTf[ccKey]
		if !ok {
			continue
		}
		attr := attrs[tfName]
		if attr == nil {
			continue
		}
		if attr.IsComputed() && !attr.IsOptional() && !attr.IsRequired() {
			delete(m, ccKey)
			changed = true
			continue
		}
		switch a := attr.(type) {
		case schema.SingleNestedAttribute:
			if sub, ok := val.(map[string]any); ok && stripComputedOnlyFromMap(sub, a.Attributes, ccToTf) {
				changed = true
			}
		case schema.ListNestedAttribute:
			if stripComputedOnlyFromSlice(val, a.NestedObject.Attributes, ccToTf) {
				changed = true
			}
		case schema.SetNestedAttribute:
			if stripComputedOnlyFromSlice(val, a.NestedObject.Attributes, ccToTf) {
				changed = true
			}
		case schema.MapNestedAttribute:
			if subMap, ok := val.(map[string]any); ok {
				for _, elem := range subMap {
					if sub, ok := elem.(map[string]any); ok && stripComputedOnlyFromMap(sub, a.NestedObject.Attributes, ccToTf) {
						changed = true
					}
				}
			}
		}
	}
	return changed
}

func stripComputedOnlyFromSlice(val any, attrs map[string]schema.Attribute, ccToTf map[string]string) bool {
	list, ok := val.([]any)
	if !ok {
		return false
	}
	changed := false
	for _, elem := range list {
		if sub, ok := elem.(map[string]any); ok && stripComputedOnlyFromMap(sub, attrs, ccToTf) {
			changed = true
		}
	}
	return changed
}

func deletePropertyPath(node any, parts []string) {
	if len(parts) == 0 || node == nil {
		return
	}
	if parts[0] == "*" {
		if list, ok := node.([]any); ok {
			for _, elem := range list {
				deletePropertyPath(elem, parts[1:])
			}
		}
		return
	}
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	if len(parts) == 1 {
		delete(m, parts[0])
		return
	}
	deletePropertyPath(m[parts[0]], parts[1:])
}

// Keep only keys present in current or planned so read-only cloud properties
// returned by GetResource (e.g. CreationDate, endpoints) do not cause false
// drift when comparing against normalized update documents.
func projectUpdateComparisonState(remote, current, planned string) (string, error) {
	var remoteDoc, currentDoc, plannedDoc map[string]any
	if err := json.Unmarshal([]byte(remote), &remoteDoc); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(current), &currentDoc); err != nil {
		return "", err
	}
	if err := json.Unmarshal([]byte(planned), &plannedDoc); err != nil {
		return "", err
	}
	projected := make(map[string]any, len(currentDoc))
	for k, v := range remoteDoc {
		if _, inCurrent := currentDoc[k]; inCurrent {
			projected[k] = v
		} else if _, inPlanned := plannedDoc[k]; inPlanned {
			projected[k] = v
		}
	}
	b, err := json.Marshal(projected)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (r *genericResource) finalizeUpdateState(ctx context.Context, id string, copyPlan tftypes.Value, response *resource.UpdateResponse) {
	// Produce a wholly-known new State by determining the final values for any attributes left unknown in the planned state.
	response.State.Raw = copyPlan
	response.Diagnostics.Append(r.populateUnknownValues(ctx, id, &response.State)...)
	if response.Diagnostics.HasError() {
		return
	}
	if len(r.collectionIdentities) > 0 {
		state, err := r.canonicalizeIdentityCollectionState(response.State.Raw)
		if err != nil {
			response.Diagnostics.AddError(
				"Unable to canonicalize unordered collection state",
				fmt.Sprintf("Unable to sort updated Terraform state by collection identity. Original Error: %s", err.Error()),
			)
			return
		}
		response.State.Raw = state
	}

	traceExit(ctx, "Resource.Update")
}

func (r *genericResource) Delete(ctx context.Context, request resource.DeleteRequest, response *resource.DeleteResponse) {
	ctx = r.bootstrapContext(ctx)

	traceEntry(ctx, "Resource.Delete")

	conn := r.provider.CloudControlAPIClient(ctx)

	id, err := r.getId(ctx, &request.State)

	if err != nil {
		response.Diagnostics.Append(ResourceIdentifierNotFoundDiag(err))

		return
	}

	err = tfcloudcontrol.DeleteResourceWithTimeout(ctx, conn, r.provider.Region(ctx), r.ccTypeName, id, r.deleteTimeout)

	if tfresource.NotFound(err) {
		response.State.RemoveResource(ctx)
		return
	}

	if err != nil {
		response.Diagnostics.Append(ServiceOperationErrorDiag("Cloud Control API", "DeleteResource", err))

		return
	}

	response.State.RemoveResource(ctx)

	traceExit(ctx, "Resource.Delete")
}

func (r *genericResource) ImportState(ctx context.Context, request resource.ImportStateRequest, response *resource.ImportStateResponse) {
	ctx = r.bootstrapContext(ctx)

	traceEntry(ctx, "Resource.ImportState")

	tflog.Debug(ctx, "Request.ID", map[string]interface{}{
		"value": hclog.Fmt("%v", request.ID),
	})

	resource.ImportStatePassthroughID(ctx, idAttributePath, request, response)

	traceExit(ctx, "Resource.ImportState")
}

// ConfigValidators returns a list of functions which will all be performed during validation.
func (r *genericResource) ConfigValidators(context.Context) []resource.ConfigValidator {
	validators := make([]resource.ConfigValidator, 0)

	if len(r.configValidators) > 0 {
		validators = append(validators, r.configValidators...)
	}

	return validators
}

// describe returns the live state of the specified resource.
func (r *genericResource) describe(ctx context.Context, client *cloudcontrol.CloudControl, id string) (*cloudcontrol.GetResourceOutput, error) {
	return tfcloudcontrol.FindResourceByTypeNameAndID(ctx, client, r.provider.Region(ctx), r.ccTypeName, id)
}

// describe returns the live state of the specified resource.
func (r *genericResource) describeWithSysTag(ctx context.Context, client *cloudcontrol.CloudControl, id string) (*cloudcontrol.GetResourceOutput, error) {
	return tfcloudcontrol.FindResourceByTypeNameAndIDWithSysTag(ctx, client, r.provider.Region(ctx), r.ccTypeName, id)
}

// getId returns the resource's primary identifier value from State.
func (r *genericResource) getId(ctx context.Context, state *tfsdk.State) (string, error) {
	var val string
	diags := state.GetAttribute(ctx, idAttributePath, &val)

	if diags.HasError() {
		return "", ccdiag.DiagnosticsError(diags)
	}

	return val, nil
}

// setId sets the resource's primary identifier value in State.
func (r *genericResource) setId(ctx context.Context, val string, state *tfsdk.State) error {
	diags := state.SetAttribute(ctx, idAttributePath, val)

	if diags.HasError() {
		return ccdiag.DiagnosticsError(diags)
	}

	return nil
}

// populateUnknownValues populates and unknown values in State with values from the current resource description.
func (r *genericResource) populateUnknownValues(ctx context.Context, id string, state *tfsdk.State) diag.Diagnostics {
	var diags diag.Diagnostics

	unknowns, err := UnknownValuePaths(ctx, state.Raw)

	if err != nil {
		diags.AddError(
			"Creation Of Terraform State Unsuccessful",
			fmt.Sprintf("Unable to set Terraform State Unknown values from Cloud Control API Properties. This is typically an error with the Terraform provider implementation. Original Error: %s", err.Error()),
		)

		return diags
	}
	if len(unknowns) == 0 {
		return nil
	}

	description, err := r.describe(ctx, r.provider.CloudControlAPIClient(ctx), id)

	if tfresource.NotFound(err) {
		diags.Append(ResourceNotFoundAfterWriteDiag(err))

		return diags
	}

	if err != nil {
		diags.Append(ServiceOperationErrorDiag("Cloud Control API", "GetResource", err))

		return diags
	}

	if description == nil {
		diags.Append(ServiceOperationEmptyResultDiag("Cloud Control API", "GetResource"))

		return diags
	}

	properties, err := r.normalizeCloudControlProperties(util.ToString(description.ResourceDescription.Properties))
	if err != nil {
		diags.AddError(
			"Creation Of Terraform State Unsuccessful",
			fmt.Sprintf("Unable to set Terraform State Unknown values from Cloud Control API Properties. This is typically an error with the Terraform provider implementation. Original Error: %s", err.Error()),
		)

		return diags
	}

	err = SetUnknownValuesFromResourceModel(ctx, state, unknowns, properties, r.ccToTfNameMap)

	if err != nil {
		diags.AddError(
			"Creation Of Terraform State Unsuccessful",
			fmt.Sprintf("Unable to set Terraform State Unknown values from Cloud Control API Properties. This is typically an error with the Terraform provider implementation. Original Error: %s", err.Error()),
		)

		return diags
	}

	//diags = SetReadOnlyFromResourceModel(ctx, state, r.readOnlyAttributePaths, util.ToString(description.ResourceDescription.Properties), r.ccToTfNameMap)
	return nil
}

// bootstrapContext injects the Cloud Control type name into logger contexts.
func (r *genericResource) normalizeCloudControlProperties(properties string) (string, error) {
	if r.ccTypeName != volcenginePrivateLinkEndpointServiceType {
		return properties, nil
	}
	expanded, _, err := expandPrivateLinkEndpointServiceZoneIDsJSON(properties)
	if err != nil {
		return "", err
	}
	return expanded, nil
}

func (r *genericResource) bootstrapContext(ctx context.Context) context.Context {
	ctx = tflog.SetField(ctx, LoggingKeyCCType, r.ccTypeName)
	//ctx = r.provider.RegisterLogger(ctx)

	return ctx
}

func MergeSystemTags(
	currentDesiredState string,
	plannedDesiredState string,
) (string, error) {

	var current map[string]interface{}
	var planned map[string]interface{}

	if err := json.Unmarshal([]byte(currentDesiredState), &current); err != nil {
		return "", fmt.Errorf("unmarshal currentDesiredState failed: %w", err)
	}
	if err := json.Unmarshal([]byte(plannedDesiredState), &planned); err != nil {
		return "", fmt.Errorf("unmarshal plannedDesiredState failed: %w", err)
	}

	// 提取 Tags
	currentTags := extractTags(current)
	plannedTags := extractTags(planned)
	if currentTags == nil {
		return plannedDesiredState, nil
	}
	if plannedTags == nil {
		plannedTags = make([]map[string]interface{}, 0)
	}

	// 构建 planned 中已有 tag 的索引（Key → exists）
	existing := make(map[string]struct{})
	for _, t := range plannedTags {
		if key, ok := t["Key"].(string); ok {
			existing[key] = struct{}{}
		}
	}

	// 将 current 中的 sys:/volc: tag 合并进 planned
	for _, t := range currentTags {
		key, ok := t["Key"].(string)
		if !ok {
			continue
		}

		if strings.HasPrefix(key, "sys:") || strings.HasPrefix(key, "volc:") {
			if _, found := existing[key]; !found {
				plannedTags = append(plannedTags, t)
				existing[key] = struct{}{}
			}
		}
	}

	// 回写 Tags
	if len(plannedTags) > 0 {
		planned["Tags"] = plannedTags
	}

	merged, err := json.Marshal(planned)
	if err != nil {
		return "", fmt.Errorf("marshal merged plannedDesiredState failed: %w", err)
	}

	return string(merged), nil
}

func extractTags(obj map[string]interface{}) []map[string]interface{} {
	raw, ok := obj["Tags"]
	if !ok {
		return nil
	}

	arr, ok := raw.([]interface{})
	if !ok {
		return nil
	}

	result := make([]map[string]interface{}, 0, len(arr))
	for _, item := range arr {
		if m, ok := item.(map[string]interface{}); ok {
			result = append(result, m)
		}
	}
	return result
}

// patchDocument returns a JSON Patch document describing the difference between `old` and `new`.
func patchDocument(old, new string) (string, error) {
	patch, err := jsonpatch.CreatePatch([]byte(old), []byte(new))

	if err != nil {
		return "", err
	}

	b, err := json.Marshal(patch)

	if err != nil {
		return "", err
	}

	return string(b), nil
}

// propertyPathToAttributePath returns the AttributePath for the specified JSON Pointer property path.
func (r *genericResource) propertyPathToAttributePath(propertyPath string) (*path.Path, error) {
	segments := strings.Split(propertyPath, "/")

	if got, expected := len(segments), 3; got < expected {
		return nil, fmt.Errorf("expected at least %d property path segments, got: %d", expected, got)
	}

	if got, expected := segments[0], ""; got != expected {
		return nil, fmt.Errorf("expected %q for the initial property path segment, got: %q", expected, got)
	}

	if got, expected := segments[1], "properties"; got != expected {
		return nil, fmt.Errorf("expected %q for the second property path segment, got: %q", expected, got)
	}

	attributePath := path.Empty()

	for _, segment := range segments[2:] {
		switch segment {
		case "", "*":
			return nil, fmt.Errorf("invalid property path segment: %q", segment)

		default:
			attributeName, ok := r.ccToTfNameMap[segment]
			if !ok {
				return nil, fmt.Errorf("attribute name mapping not found: %s", segment)
			}
			attributePath = attributePath.AtName(attributeName)
		}
	}

	return &attributePath, nil
}
