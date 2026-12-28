package cpln

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"testing"

	client "github.com/controlplane-com/terraform-provider-cpln/internal/provider/client"
	models "github.com/controlplane-com/terraform-provider-cpln/internal/provider/models/org"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

/*** Unit Tests ***/

// TestOrgAuthConfigRoundTrip verifies the auth config sent to the API and the state built from its response.
func TestOrgAuthConfigRoundTrip(t *testing.T) {
	// Define the table of cases
	cases := []struct {
		name  string
		model models.AuthConfigModel
		want  string
	}{
		{
			name: "allowed providers without domains",
			model: models.AuthConfigModel{
				DomainAutoMembers: types.SetNull(types.StringType),
				SamlOnly:          types.BoolValue(false),
				AllowedProviders:  orgStringSet("google", "microsoft"),
			},
			want: `{"samlOnly":false,"allowedProviders":["google","microsoft"]}`,
		},
		{
			name: "domains without allowed providers",
			model: models.AuthConfigModel{
				DomainAutoMembers: orgStringSet("example.com"),
				SamlOnly:          types.BoolValue(true),
				AllowedProviders:  types.SetNull(types.StringType),
			},
			want: `{"domainAutoMembers":["example.com"],"samlOnly":true}`,
		},
		{
			name: "neither domains nor allowed providers",
			model: models.AuthConfigModel{
				DomainAutoMembers: types.SetNull(types.StringType),
				SamlOnly:          types.BoolValue(false),
				AllowedProviders:  types.SetNull(types.StringType),
			},
			want: `{"samlOnly":false}`,
		},
	}

	// Run each case
	for _, tc := range cases {
		// Run the case as a subtest
		t.Run(tc.name, func(t *testing.T) {
			// Initialize an operator that collects diagnostics
			diags := diag.Diagnostics{}
			operator := OrgResourceOperator{}
			operator.Init(context.Background(), &diags, nil, OrgResourceModel{})

			// Build the state the model represents
			state := FlattenList(context.Background(), &diags, []models.AuthConfigModel{tc.model})

			// Serialize the request the way the client sends it
			got, err := json.Marshal(operator.buildAuthConfig(state))
			if err != nil {
				t.Fatalf("failed to marshal auth config: %v", err)
			}

			// Verify the request body matches the expected JSON
			if string(got) != tc.want {
				t.Fatalf("request = %s, want %s", got, tc.want)
			}

			// Decode the same JSON the way the client reads a response
			response := client.AuthConfig{}
			if err := json.Unmarshal([]byte(tc.want), &response); err != nil {
				t.Fatalf("failed to unmarshal auth config: %v", err)
			}

			// Verify the state built from the response matches the original state
			if flattened := operator.flattenAuthConfig(&response); !flattened.Equal(state) {
				t.Fatalf("state = %s, want %s", flattened, state)
			}

			// Verify that no diagnostics were raised along the way
			if diags.HasError() {
				t.Fatalf("unexpected diagnostics: %v", diags)
			}
		})
	}
}

// TestOrgValidateConfig exercises every relevant decision branch of the auth config validation.
func TestOrgValidateConfig(t *testing.T) {
	// Define the table of cases
	cases := []struct {
		name       string
		authConfig []models.AuthConfigModel
		wantErrors int
	}{
		{
			name: "auth config is not configured",
		},
		{
			name: "allowed providers on their own",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: types.SetNull(types.StringType),
				SamlOnly:          types.BoolNull(),
				AllowedProviders:  orgStringSet("google"),
			}},
		},
		{
			name: "allowed providers with saml only disabled and no domains",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: orgStringSet(),
				SamlOnly:          types.BoolValue(false),
				AllowedProviders:  orgStringSet("google"),
			}},
		},
		{
			name: "saml only with domains",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: orgStringSet("example.com"),
				SamlOnly:          types.BoolValue(true),
				AllowedProviders:  types.SetNull(types.StringType),
			}},
		},
		{
			name: "allowed providers with saml only",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: types.SetNull(types.StringType),
				SamlOnly:          types.BoolValue(true),
				AllowedProviders:  orgStringSet("google"),
			}},
			wantErrors: 1,
		},
		{
			name: "allowed providers with domains",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: orgStringSet("example.com"),
				SamlOnly:          types.BoolValue(false),
				AllowedProviders:  orgStringSet("google"),
			}},
			wantErrors: 1,
		},
		{
			name: "allowed providers with saml only and domains",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: orgStringSet("example.com"),
				SamlOnly:          types.BoolValue(true),
				AllowedProviders:  orgStringSet("google"),
			}},
			wantErrors: 2,
		},
		{
			name: "unknown allowed providers are left to the API",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: orgStringSet("example.com"),
				SamlOnly:          types.BoolValue(true),
				AllowedProviders:  types.SetUnknown(types.StringType),
			}},
		},
		{
			name: "unknown saml only and domains are left to the API",
			authConfig: []models.AuthConfigModel{{
				DomainAutoMembers: types.SetUnknown(types.StringType),
				SamlOnly:          types.BoolUnknown(),
				AllowedProviders:  orgStringSet("google"),
			}},
		},
	}

	// Load the schema the configuration is validated against
	ctx := context.Background()
	orgResource := OrgResource{}
	schemaResp := fwresource.SchemaResponse{}
	orgResource.Schema(ctx, fwresource.SchemaRequest{}, &schemaResp)

	// Run each case
	for _, tc := range cases {
		// Run the case as a subtest
		t.Run(tc.name, func(t *testing.T) {
			// Start from a configuration with no attributes set
			diags := diag.Diagnostics{}
			plan := tfsdk.Plan{
				Schema: schemaResp.Schema,
				Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil),
			}

			// Set the auth config under test
			diags.Append(plan.SetAttribute(ctx, path.Root("auth_config"), FlattenList(ctx, &diags, tc.authConfig))...)
			if diags.HasError() {
				t.Fatalf("failed to build the configuration: %v", diags)
			}

			// Invoke the method under test
			resp := fwresource.ValidateConfigResponse{}
			orgResource.ValidateConfig(ctx, fwresource.ValidateConfigRequest{Config: tfsdk.Config{Schema: plan.Schema, Raw: plan.Raw}}, &resp)

			// Verify the number of reported errors
			if got := resp.Diagnostics.ErrorsCount(); got != tc.wantErrors {
				t.Fatalf("errors = %d, want %d: %v", got, tc.wantErrors, resp.Diagnostics)
			}
		})
	}
}

// orgStringSet constructs a known set of strings from the given values.
func orgStringSet(values ...string) types.Set {
	// Convert each value into a Terraform string
	elements := make([]attr.Value, len(values))
	for i, value := range values {
		elements[i] = types.StringValue(value)
	}

	// Return the constructed set
	return types.SetValueMust(types.StringType, elements)
}

/*** Acceptance Test ***/

// TestAccControlPlaneOrg_basic performs an acceptance test for the resource.
func TestAccControlPlaneOrg_basic(t *testing.T) {
	// Initialize the test
	resourceTest := NewOrgResourceTest()

	// Run the acceptance test case for the resource, covering create, read, update, and import functionalities
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t, "ORG") },
		ProtoV6ProviderFactories: GetProviderServer(),
		CheckDestroy:             resourceTest.CheckDestroy,
		Steps:                    resourceTest.Steps,
	})
}

/*** Resource Test ***/

// OrgResourceTest defines the necessary functionality to test the resource.
type OrgResourceTest struct {
	Steps      []resource.TestStep
	RandomName string
}

// NewOrgResourceTest creates a OrgResourceTest with initialized test cases.
func NewOrgResourceTest() OrgResourceTest {
	// Create a resource test instance
	resourceTest := OrgResourceTest{
		RandomName: acctest.RandStringFromCharSet(10, acctest.CharSetAlphaNum),
	}

	// Initialize the test steps slice
	steps := []resource.TestStep{}

	// Fill the steps slice
	steps = append(steps, resourceTest.NewDefaultScenario()...)
	steps = append(steps, resourceTest.NewAllowedProvidersLifecycleScenario()...)

	// Set the cases for the resource test
	resourceTest.Steps = steps

	// Return the resource test
	return resourceTest
}

// CheckDestroy verifies that all resources have been destroyed.
func (ort *OrgResourceTest) CheckDestroy(s *terraform.State) error {
	// Log the start of the destroy check with the count of resources in the root module
	tflog.Info(TestLoggerContext, fmt.Sprintf("Starting CheckDestroy for cpln_org resources. Total resources: %d", len(s.RootModule().Resources)))

	// If no resources are present in the Terraform state, log and return early
	if len(s.RootModule().Resources) == 0 {
		return errors.New("CheckDestroy error: no resources found in the state to verify")
	}

	// Iterate through each resource in the state
	for _, rs := range s.RootModule().Resources {
		// Log the resource type being checked
		tflog.Info(TestLoggerContext, fmt.Sprintf("Checking resource type: %s", rs.Type))

		// Continue only if the resource is as expected
		if rs.Type != "cpln_org" {
			continue
		}

		// Retrieve the name for the current resource
		orgName := rs.Primary.ID
		tflog.Info(TestLoggerContext, fmt.Sprintf("Checking existence of org with name: %s", orgName))

		// Use the TestProvider client to check if the API resource still exists in the data service
		org, code, err := TestProvider.client.GetOrg()

		// If a 404 status code is returned, it indicates the API resource was deleted
		if code == 404 {
			continue
		}

		// If an error occurs during the request, return an error
		if err != nil {
			return fmt.Errorf("error occurred while checking if org %s exists: %w", orgName, err)
		}

		// Make sure that logging is reset after resource deletion
		if org.Spec.Logging != nil || (org.Spec.ExtraLogging != nil && len(*org.Spec.ExtraLogging) != 0) {
			return fmt.Errorf("Org Spec Logging still exists. Org Name: %s", *org.Name)
		}

		// Make sure that auth config is reset after resource deletion
		if org.Spec.AuthConfig != nil {
			return fmt.Errorf("Org Spec Auth Config still exists. Org Name: %s", *org.Name)
		}

		// Make sure that tracing is reset after resource deletion
		if org.Spec.Tracing != nil {
			return fmt.Errorf("Org Spec Tracing still exists. Org Name: %s", *org.Name)
		}
	}

	// Log successful completion of the destroy check
	tflog.Info(TestLoggerContext, "All cpln_org resources have been successfully destroyed")
	return nil
}

// Test Scenarios //

// NewDefaultScenario creates a test case with initial and updated configurations.
func (ort *OrgResourceTest) NewDefaultScenario() []resource.TestStep {
	// Define necessary variables
	resourceName := "new"

	cLogging := OrgLoggingResourceTestCase{
		ProviderTestCase: ProviderTestCase{
			Kind:            "org",
			ResourceName:    "tf-logging",
			ResourceAddress: "cpln_org_logging.tf-logging",
			Name:            OrgName,
			Description:     OrgName,
		},
	}

	// Build test steps
	initialConfig, initialStep := ort.BuildInitialTestStep(resourceName)
	caseUpdate1 := ort.BuildUpdate1TestStep(initialConfig.ProviderTestCase)
	caseUpdate2 := ort.BuildUpdate2TestStep(initialConfig.ProviderTestCase, cLogging)
	caseUpdate3 := ort.BuildUpdate3TestStep(initialConfig.ProviderTestCase, cLogging)

	// Return the complete test steps
	return []resource.TestStep{
		// Create & Read
		initialStep,
		// Import State
		{
			ResourceName: initialConfig.ResourceAddress,
			ImportState:  true,
		},
		// Update & Read
		caseUpdate1,
		caseUpdate2,
		caseUpdate3,
		// Revert the resource to its initial state
		initialStep,
	}
}

// NewAllowedProvidersLifecycleScenario creates a test case that walks allowed_providers through every state transition.
func (ort *OrgResourceTest) NewAllowedProvidersLifecycleScenario() []resource.TestStep {
	// Create the test case with metadata and descriptions
	c := OrgResourceTestCase{
		ProviderTestCase: ProviderTestCase{
			Kind:            "org",
			ResourceName:    "new",
			ResourceAddress: "cpln_org.new",
			Name:            OrgName,
			Description:     OrgName,
		},
	}

	// Build test steps
	absentStep := ort.BuildAllowedProvidersAbsentStep(c)
	emptyBlockStep := ort.BuildAllowedProvidersEmptyBlockStep(c)
	singleStep := ort.BuildAllowedProvidersSingleStep(c)
	multipleStep := ort.BuildAllowedProvidersMultipleStep(c)
	allStep := ort.BuildAllowedProvidersAllStep(c)
	domainsStep := ort.BuildAllowedProvidersReplacedByDomainsStep(c)

	// Return the complete test steps
	return []resource.TestStep{
		// Absent, then an auth_config block that sets nothing
		absentStep,
		emptyBlockStep,
		// Grow from one provider to all of them
		singleStep,
		multipleStep,
		allStep,
		// Import State
		{
			ResourceName:      c.ResourceAddress,
			ImportState:       true,
			ImportStateVerify: true,
		},
		// Shrink
		multipleStep,
		// Refuse the configurations the API does not accept
		ort.BuildAllowedProvidersWithSamlOnlyStep(c),
		ort.BuildAllowedProvidersWithDomainsStep(c),
		ort.BuildAllowedProvidersUnsupportedValueStep(c),
		ort.BuildAllowedProvidersEmptyListStep(c),
		// Switch to domain_auto_members and back
		domainsStep,
		singleStep,
		// Complete removal
		absentStep,
	}
}

// Test Cases //

// BuildInitialTestStep returns a default initial test step and its associated test case for the resource.
func (ort *OrgResourceTest) BuildInitialTestStep(resourceName string) (OrgResourceTestCase, resource.TestStep) {
	// Create the test case with metadata and descriptions
	c := OrgResourceTestCase{
		ProviderTestCase: ProviderTestCase{
			Kind:              "org",
			ResourceName:      resourceName,
			ResourceAddress:   fmt.Sprintf("cpln_org.%s", resourceName),
			Name:              OrgName,
			Description:       OrgName,
			DescriptionUpdate: "testing",
		},
	}

	// Initialize and return the inital test step
	return c, resource.TestStep{
		Config: ort.HclRequiredOnly(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.GetDefaultChecks(c.Description, "0"),
			c.TestCheckNestedBlocks("observability", []map[string]interface{}{
				{
					"logs_retention_days":    "30",
					"metrics_retention_days": "30",
					"traces_retention_days":  "30",
				},
			}),
		),
	}
}

// BuildUpdate1TestStep returns a test step for the update.
func (ort *OrgResourceTest) BuildUpdate1TestStep(initialCase ProviderTestCase) resource.TestStep {
	// Create the test case with metadata and descriptions
	c := OrgResourceTestCase{
		ProviderTestCase: initialCase,
	}

	// Initialize and return the inital test step
	return resource.TestStep{
		Config: ort.HclUpdateWithMinimalOptionals(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.GetDefaultChecks(c.DescriptionUpdate, "2"),
			c.TestCheckNestedBlocks("observability", []map[string]interface{}{
				{
					"logs_retention_days":    "55",
					"metrics_retention_days": "65",
					"traces_retention_days":  "75",
					"default_alert_emails":   []string{"bob@example.com", "rob@example.com"},
				},
			}),
			c.TestCheckNestedBlocks("security", []map[string]interface{}{
				{},
			}),
		),
	}
}

// BuildUpdate2TestStep returns a test step for the update.
func (ort *OrgResourceTest) BuildUpdate2TestStep(initialCase ProviderTestCase, cLogging OrgLoggingResourceTestCase) resource.TestStep {
	// Create the test case with metadata and descriptions
	c := OrgResourceTestCase{
		ProviderTestCase: initialCase,
	}

	// Initialize and return the inital test step
	return resource.TestStep{
		Config: ort.HclUpdateWithLogging(c, cLogging),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.GetDefaultChecks(c.DescriptionUpdate, "2"),
			c.TestCheckNestedBlocks("observability", []map[string]interface{}{
				{
					"logs_retention_days":    "55",
					"metrics_retention_days": "65",
					"traces_retention_days":  "75",
					"default_alert_emails":   []string{"bob@example.com", "rob@example.com", "abby@example.com"},
				},
			}),
			c.TestCheckNestedBlocks("security", []map[string]interface{}{
				{},
			}),
			cLogging.TestCheckNestedBlocks("coralogix_logging", []map[string]interface{}{
				{
					"cluster":     "coralogix.com",
					"credentials": GetSelfLink(OrgName, "secret", fmt.Sprintf("tf-opaque-random-coralogix-%s", ort.RandomName)),
					"app":         "{workload}",
					"subsystem":   "{org}",
				},
			}),
			cLogging.TestCheckNestedBlocks("datadog_logging", []map[string]interface{}{
				{
					"host":        "http-intake.logs.datadoghq.com",
					"credentials": GetSelfLink(OrgName, "secret", fmt.Sprintf("tf-opaque-random-datadog-00-%s", ort.RandomName)),
				},
				{
					"host":        "http-intake.logs.datadoghq.com",
					"credentials": GetSelfLink(OrgName, "secret", fmt.Sprintf("tf-opaque-random-datadog-01-%s", ort.RandomName)),
				},
			}),
		),
	}
}

// BuildUpdate3TestStep returns a test step for the update.
func (ort *OrgResourceTest) BuildUpdate3TestStep(initialCase ProviderTestCase, cLogging OrgLoggingResourceTestCase) resource.TestStep {
	// Create the test case with metadata and descriptions
	c := OrgResourceTestCase{
		ProviderTestCase: initialCase,
	}

	// Initialize and return the inital test step
	return resource.TestStep{
		Config: ort.HclUpdateWithAllAttributes(c, cLogging),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.GetDefaultChecks(c.DescriptionUpdate, "2"),
			c.TestCheckNestedBlocks("observability", []map[string]interface{}{
				{
					"logs_retention_days":    "55",
					"metrics_retention_days": "65",
					"traces_retention_days":  "75",
					"default_alert_emails":   []string{"bob@example.com", "rob@example.com", "abby@example.com", "david@example.com"},
				},
			}),
			c.TestCheckNestedBlocks("security", []map[string]interface{}{
				{
					"threat_detection": []map[string]interface{}{
						{
							"enabled":          "true",
							"minimum_severity": "warning",
							"syslog": []map[string]interface{}{
								{
									"transport": "tcp",
									"host":      "example.com",
									"port":      "8080",
								},
							},
						},
					},
				},
			}),
			cLogging.TestCheckNestedBlocks("coralogix_logging", []map[string]interface{}{
				{
					"cluster":     "coralogix.com",
					"credentials": GetSelfLink(OrgName, "secret", fmt.Sprintf("tf-opaque-random-coralogix-%s", ort.RandomName)),
					"app":         "{workload}",
					"subsystem":   "{org}",
				},
			}),
			cLogging.TestCheckNestedBlocks("datadog_logging", []map[string]interface{}{
				{
					"host":        "http-intake.logs.datadoghq.com",
					"credentials": GetSelfLink(OrgName, "secret", fmt.Sprintf("tf-opaque-random-datadog-00-%s", ort.RandomName)),
				},
				{
					"host":        "http-intake.logs.datadoghq.com",
					"credentials": GetSelfLink(OrgName, "secret", fmt.Sprintf("tf-opaque-random-datadog-01-%s", ort.RandomName)),
				},
			}),
		),
	}
}

// BuildAllowedProvidersAbsentStep returns a test step without an auth_config block.
func (ort *OrgResourceTest) BuildAllowedProvidersAbsentStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config: ort.AllowedProvidersAbsentHcl(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.Exists(),
			c.TestCheckNestedBlocks("auth_config", []map[string]interface{}{}),
		),
	}
}

// BuildAllowedProvidersEmptyBlockStep returns a test step with an auth_config block that sets nothing.
func (ort *OrgResourceTest) BuildAllowedProvidersEmptyBlockStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config: ort.AllowedProvidersEmptyBlockHcl(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.Exists(),
			c.TestCheckNestedBlocks("auth_config", []map[string]interface{}{
				{
					"domain_auto_members": []string{},
					"saml_only":           "false",
					"allowed_providers":   []string{},
				},
			}),
		),
	}
}

// BuildAllowedProvidersSingleStep returns a test step that allows one provider.
func (ort *OrgResourceTest) BuildAllowedProvidersSingleStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config: ort.AllowedProvidersSingleHcl(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.Exists(),
			c.TestCheckNestedBlocks("auth_config", []map[string]interface{}{
				{
					"domain_auto_members": []string{},
					"saml_only":           "false",
					"allowed_providers":   []string{"google"},
				},
			}),
		),
	}
}

// BuildAllowedProvidersMultipleStep returns a test step that allows two providers.
func (ort *OrgResourceTest) BuildAllowedProvidersMultipleStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config: ort.AllowedProvidersMultipleHcl(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.Exists(),
			c.TestCheckNestedBlocks("auth_config", []map[string]interface{}{
				{
					"domain_auto_members": []string{},
					"saml_only":           "false",
					"allowed_providers":   []string{"google", "microsoft"},
				},
			}),
		),
	}
}

// BuildAllowedProvidersAllStep returns a test step that allows every provider by name.
func (ort *OrgResourceTest) BuildAllowedProvidersAllStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config: ort.AllowedProvidersAllHcl(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.Exists(),
			c.TestCheckNestedBlocks("auth_config", []map[string]interface{}{
				{
					"domain_auto_members": []string{},
					"saml_only":           "false",
					"allowed_providers":   []string{"email", "github", "google", "microsoft"},
				},
			}),
		),
	}
}

// BuildAllowedProvidersReplacedByDomainsStep returns a test step that sets domain_auto_members in place of allowed_providers.
func (ort *OrgResourceTest) BuildAllowedProvidersReplacedByDomainsStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config: ort.AllowedProvidersReplacedByDomainsHcl(c),
		Check: resource.ComposeAggregateTestCheckFunc(
			c.Exists(),
			c.TestCheckNestedBlocks("auth_config", []map[string]interface{}{
				{
					"domain_auto_members": []string{"example.com"},
					"saml_only":           "false",
					"allowed_providers":   []string{},
				},
			}),
		),
	}
}

// BuildAllowedProvidersWithSamlOnlyStep returns a test step that expects allowed_providers to be refused with saml_only.
func (ort *OrgResourceTest) BuildAllowedProvidersWithSamlOnlyStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config:      ort.AllowedProvidersWithSamlOnlyHcl(c),
		ExpectError: regexp.MustCompile(`cannot\s+be\s+used\s+when\s+'saml_only'\s+is\s+true`),
	}
}

// BuildAllowedProvidersWithDomainsStep returns a test step that expects allowed_providers to be refused with domain_auto_members.
func (ort *OrgResourceTest) BuildAllowedProvidersWithDomainsStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config:      ort.AllowedProvidersWithDomainsHcl(c),
		ExpectError: regexp.MustCompile(`cannot\s+be\s+used\s+together\s+with\s+'domain_auto_members'`),
	}
}

// BuildAllowedProvidersUnsupportedValueStep returns a test step that expects a provider outside the valid values to be refused.
func (ort *OrgResourceTest) BuildAllowedProvidersUnsupportedValueStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config:      ort.AllowedProvidersUnsupportedValueHcl(c),
		ExpectError: regexp.MustCompile(`value\s+must\s+be\s+one\s+of`),
	}
}

// BuildAllowedProvidersEmptyListStep returns a test step that expects an empty allowed_providers list to be refused.
func (ort *OrgResourceTest) BuildAllowedProvidersEmptyListStep(c OrgResourceTestCase) resource.TestStep {
	// Initialize and return the test step
	return resource.TestStep{
		Config:      ort.AllowedProvidersEmptyListHcl(c),
		ExpectError: regexp.MustCompile(`must\s+contain\s+at\s+least\s+1\s+elements`),
	}
}

// Configs //

// HclRequiredOnly returns a minimal HCL block for an Org resource with default observability settings.
func (ort *OrgResourceTest) HclRequiredOnly(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// HclUpdateWithMinimalOptionals returns a minimal update HCL block for an Org resource including description, tags, and observability tweaks.
func (ort *OrgResourceTest) HclUpdateWithMinimalOptionals(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  description             = "%s"
  session_timeout_seconds = 50000

  tags = {
    terraform_generated = "true"
    example             = "true"
  }

  observability {
    logs_retention_days    = 55
    metrics_retention_days = 65
    traces_retention_days  = 75
    default_alert_emails   = ["bob@example.com", "rob@example.com"]
  }

  security {}
}
`, c.ResourceName, c.DescriptionUpdate)
}

// HclUpdateWithLogging returns a minimal update HCL block for an Org resource including description, tags, and observability tweaks and logging.
func (ort *OrgResourceTest) HclUpdateWithLogging(c OrgResourceTestCase, cLogging OrgLoggingResourceTestCase) string {
	return fmt.Sprintf(`
variable random_name {
  type    = string
  default = "%s"
}

resource "cpln_org" "%s" {
  description             = "%s"
  session_timeout_seconds = 50000

  tags = {
    terraform_generated = "true"
    example             = "true"
  }

  observability {
    logs_retention_days    = 55
    metrics_retention_days = 65
    traces_retention_days  = 75
    default_alert_emails   = ["bob@example.com", "rob@example.com", "abby@example.com"]
  }

  security {}
}

resource "cpln_secret" "opaque-coralogix" {
  name        = "tf-opaque-random-coralogix-${var.random_name}"
  description = "opaque description opaque-random-tbd"

  tags = {
    terraform_generated = "true"
    acceptance_test     = "true"
    secret_type         = "opaque"
  }

  opaque {
    payload  = "opaque_secret_payload"
    encoding = "plain"
  }
}

resource "cpln_secret" "opaque-datadog" {
  name        = "tf-opaque-random-datadog-00-${var.random_name}"
	description = "opaque description"

  tags = {
    terraform_generated = "true"
    acceptance_test     = "true"
    secret_type         = "opaque"
  }

  opaque {
    payload  = "opaque_secret_payload"
    encoding = "plain"
  }
}

resource "cpln_secret" "opaque-datadog-1" {
  name        = "tf-opaque-random-datadog-01-${var.random_name}"
  description = "opaque description"

  tags = {
    terraform_generated = "true"
    acceptance_test = "true"
    secret_type = "opaque"
  }

  opaque {
    payload  = "opaque_secret_payload"
    encoding = "plain"
  }
}

resource "cpln_org_logging" "%s" {

  coralogix_logging {
    cluster = "coralogix.com"

    // Opaque Secret Only
    credentials = cpln_secret.opaque-coralogix.self_link

    app       = "{workload}"
    subsystem = "{org}"
  }

  datadog_logging {
    host = "http-intake.logs.datadoghq.com"

    // Opaque Secret Only
    credentials = cpln_secret.opaque-datadog.self_link
  }

  datadog_logging {
    host = "http-intake.logs.datadoghq.com"

    // Opaque Secret Only
    credentials = cpln_secret.opaque-datadog-1.self_link
  }
}
`, ort.RandomName, c.ResourceName, c.DescriptionUpdate, cLogging.ResourceName)
}

// HclUpdateWithAllAttributes returns a full update HCL block for an Org resource with threat detection and observability customizations.
func (ort *OrgResourceTest) HclUpdateWithAllAttributes(c OrgResourceTestCase, cLogging OrgLoggingResourceTestCase) string {
	return fmt.Sprintf(`
variable random_name {
  type    = string
  default = "%s"
}

resource "cpln_org" "%s" {
  description             = "%s"
  session_timeout_seconds = 50000

  tags = {
    terraform_generated = "true"
    example             = "true"
  }

  observability {
    logs_retention_days    = 55
    metrics_retention_days = 65
    traces_retention_days  = 75
    default_alert_emails   = ["bob@example.com", "rob@example.com", "abby@example.com", "david@example.com"]
  }

  security {
    threat_detection {
      enabled          = true
      minimum_severity = "warning"

      syslog {
        transport = "tcp"
        host      = "example.com"
        port      = 8080
      }
    }
  }
}

resource "cpln_secret" "opaque-coralogix" {
  name        = "tf-opaque-random-coralogix-${var.random_name}"
  description = "opaque description opaque-random-tbd"

  tags = {
    terraform_generated = "true"
    acceptance_test     = "true"
    secret_type         = "opaque"
  }

  opaque {
    payload  = "opaque_secret_payload"
    encoding = "plain"
  }
}

resource "cpln_secret" "opaque-datadog" {
  name        = "tf-opaque-random-datadog-00-${var.random_name}"
	description = "opaque description"

  tags = {
    terraform_generated = "true"
    acceptance_test     = "true"
    secret_type         = "opaque"
  }

  opaque {
    payload  = "opaque_secret_payload"
    encoding = "plain"
  }
}

resource "cpln_secret" "opaque-datadog-1" {
  name        = "tf-opaque-random-datadog-01-${var.random_name}"
  description = "opaque description"

  tags = {
    terraform_generated = "true"
    acceptance_test = "true"
    secret_type = "opaque"
  }

  opaque {
    payload  = "opaque_secret_payload"
    encoding = "plain"
  }
}

resource "cpln_org_logging" "%s" {

  coralogix_logging {
    cluster = "coralogix.com"

    // Opaque Secret Only
    credentials = cpln_secret.opaque-coralogix.self_link

    app       = "{workload}"
    subsystem = "{org}"
  }

  datadog_logging {
    host = "http-intake.logs.datadoghq.com"

    // Opaque Secret Only
    credentials = cpln_secret.opaque-datadog.self_link
  }

  datadog_logging {
    host = "http-intake.logs.datadoghq.com"

    // Opaque Secret Only
    credentials = cpln_secret.opaque-datadog-1.self_link
  }
}
`, ort.RandomName, c.ResourceName, c.DescriptionUpdate, cLogging.ResourceName)
}

// AllowedProvidersAbsentHcl returns an HCL block for an Org resource without an auth_config block.
func (ort *OrgResourceTest) AllowedProvidersAbsentHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersEmptyBlockHcl returns an HCL block for an Org resource with an auth_config block that sets nothing.
func (ort *OrgResourceTest) AllowedProvidersEmptyBlockHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {}

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersSingleHcl returns an HCL block for an Org resource that allows one provider.
func (ort *OrgResourceTest) AllowedProvidersSingleHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    allowed_providers = ["google"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersMultipleHcl returns an HCL block for an Org resource that allows two providers.
func (ort *OrgResourceTest) AllowedProvidersMultipleHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    allowed_providers = ["microsoft", "google"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersAllHcl returns an HCL block for an Org resource that allows every provider by name.
func (ort *OrgResourceTest) AllowedProvidersAllHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    domain_auto_members = []
    saml_only           = false
    allowed_providers   = ["microsoft", "google", "github", "email"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersReplacedByDomainsHcl returns an HCL block for an Org resource that sets domain_auto_members without allowed_providers.
func (ort *OrgResourceTest) AllowedProvidersReplacedByDomainsHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    domain_auto_members = ["example.com"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersWithSamlOnlyHcl returns an HCL block for an Org resource that combines allowed_providers with saml_only.
func (ort *OrgResourceTest) AllowedProvidersWithSamlOnlyHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    saml_only         = true
    allowed_providers = ["google"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersWithDomainsHcl returns an HCL block for an Org resource that combines allowed_providers with domain_auto_members.
func (ort *OrgResourceTest) AllowedProvidersWithDomainsHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    domain_auto_members = ["example.com"]
    allowed_providers   = ["google"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersUnsupportedValueHcl returns an HCL block for an Org resource that lists a provider the API does not support.
func (ort *OrgResourceTest) AllowedProvidersUnsupportedValueHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    allowed_providers = ["google", "saml"]
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

// AllowedProvidersEmptyListHcl returns an HCL block for an Org resource with an empty allowed_providers list.
func (ort *OrgResourceTest) AllowedProvidersEmptyListHcl(c OrgResourceTestCase) string {
	return fmt.Sprintf(`
resource "cpln_org" "%s" {
  auth_config {
    allowed_providers = []
  }

  observability {
    logs_retention_days    = 30
    metrics_retention_days = 30
    traces_retention_days  = 30
  }
}
`, c.ResourceName)
}

/*** Resource Test Case ***/

// OrgResourceTestCase defines a specific resource test case.
type OrgResourceTestCase struct {
	ProviderTestCase
}

// Exists verifies that a specified resource exist within the Terraform state and in the data service.
func (ortc *OrgResourceTestCase) Exists() resource.TestCheckFunc {
	return func(s *terraform.State) error {
		// Log the start of the existence check with the resource count
		tflog.Info(TestLoggerContext, fmt.Sprintf("Checking existence of org: %s. Total resources: %d", ortc.Name, len(s.RootModule().Resources)))

		// Retrieve the resource from the Terraform state
		rs, ok := s.RootModule().Resources[ortc.ResourceAddress]
		if !ok {
			return fmt.Errorf("resource not found in state: %s", ortc.ResourceAddress)
		}

		// Ensure the resource ID matches the expected API resource name
		if rs.Primary.ID != ortc.Name {
			return fmt.Errorf("resource ID %s does not match expected org name %s", rs.Primary.ID, ortc.Name)
		}

		// Retrieve the API resource from the external system using the provider client
		remoteOrg, _, err := TestProvider.client.GetOrg()
		if err != nil {
			return fmt.Errorf("error retrieving org from external system: %w", err)
		}

		// Verify the API resource name from the external system matches the expected resource name
		if *remoteOrg.Name != ortc.Name {
			return fmt.Errorf("mismatch in org name: expected %s, got %s", ortc.Name, *remoteOrg.Name)
		}

		// Log successful verification of API resource existence
		tflog.Info(TestLoggerContext, fmt.Sprintf("org %s verified successfully in both state and external system.", ortc.Name))
		return nil
	}
}
