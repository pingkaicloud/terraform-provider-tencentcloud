package tke

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/common"
	tccommon "github.com/tencentcloudstack/terraform-provider-tencentcloud/tencentcloud/common"
	"github.com/tencentcloudstack/terraform-provider-tencentcloud/tencentcloud/connectivity"
)

const nodePoolTestClusterResponse = `{"Response":{"Clusters":[{"ClusterId":"cls-test","ClusterName":"test","ClusterType":"MANAGED_CLUSTER","ClusterStatus":"Running","ClusterOs":"test","ClusterVersion":"1.34.1","ClusterDescription":"","Property":"{}","ProjectId":0,"ClusterNodeNum":0,"ClusterNetworkSettings":{"VpcId":"vpc-test","Ipvs":false}}]}}`

func nodePoolTestDetails(status string) string {
	return fmt.Sprintf(`{"Response":{"NodePool":{"NodePoolId":"np-test","LifeState":"normal","LaunchConfigurationId":"asc-test","AutoscalingGroupId":"asg-test","AutoscalingGroupStatus":%q,"MinNodesNum":0,"MaxNodesNum":10,"DesiredNodesNum":0,"NodeCountSummary":{"AutoscalingAdded":{"Total":0},"ManuallyAdded":{"Total":0}}}}}`, status)
}

func TestNodePoolCreateReadTimeout(t *testing.T) {
	budget := tccommon.ReadRetryTimeout + 3*time.Minute
	for _, tt := range []struct {
		name        string
		timeout     time.Duration
		createDelay time.Duration
		wantErr     string
	}{
		{"ASG takes longer than an ordinary read", budget, time.Minute, ""},
		{"create already used most of its budget", budget, 4 * time.Minute, "enabling"},
		{"no time left for the final read", time.Minute, time.Minute, "create timeout expired"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// LifeState can be normal while the scaling group is still enabling.
				var enabledAt time.Time
				oldTransport := http.DefaultTransport
				t.Cleanup(func() { http.DefaultTransport = oldTransport })
				http.DefaultTransport = tkeTestTransport(func(req *http.Request) (*http.Response, error) {
					body := `{"Response":{}}`
					switch action := req.Header.Get("X-TC-Action"); action {
					case "CreateClusterNodePool":
						time.Sleep(tt.createDelay)
						enabledAt = time.Now().Add(tccommon.ReadRetryTimeout + time.Minute)
						body = `{"Response":{"NodePoolId":"np-test"}}`
					case "DescribeClusters":
						body = nodePoolTestClusterResponse
					case "DescribeClusterNodePoolDetail":
						status := "enabling"
						if !time.Now().Before(enabledAt) {
							status = "enabled"
						}
						body = nodePoolTestDetails(status)
					case "DescribeClusterInstances":
						body = `{"Response":{"TotalCount":0,"InstanceSet":[]}}`
					case "DescribeLaunchConfigurations", "DescribeAutoScalingGroups",
						"ModifyNodePoolInstanceTypes", "ModifyLaunchConfigurationAttributes", "ModifyClusterNodePool", "ModifyAutoScalingGroup":
					default:
						return nil, fmt.Errorf("unexpected action %s", action)
					}
					return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				})
				meta := tkeTestMeta{client: &connectivity.TencentCloudClient{
					Credential: common.NewCredential("test-id", "test-key"), Region: "ap-beijing", Protocol: "https", Domain: "example.invalid",
				}}
				r := ResourceTencentCloudKubernetesNodePool()
				cfg := terraform.NewResourceConfigRaw(map[string]interface{}{
					"cluster_id": "cls-test", "name": "test", "vpc_id": "vpc-test", "min_size": 0, "max_size": 10,
					"auto_scaling_config": []interface{}{map[string]interface{}{"instance_type": "S9.LARGE8", "key_ids": []interface{}{"skey-test"}}},
					"timeouts":            []interface{}{map[string]interface{}{"create": tt.timeout.String()}},
				})
				diff, err := r.Diff(t.Context(), nil, cfg, meta)
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				state, diags := r.Apply(t.Context(), nil, diff, meta)
				if state == nil || state.ID != "cls-test#np-test" {
					t.Fatalf("expected created pool ID, got %#v, diagnostics: %v", state, diags)
				}
				if tt.wantErr != "" {
					if !diags.HasError() || !strings.Contains(fmt.Sprint(diags), tt.wantErr) || time.Since(start) != tt.timeout {
						t.Fatalf("expected %q at %s, got %s, diagnostics: %v", tt.wantErr, tt.timeout, time.Since(start), diags)
					}
					return
				}
				if diags.HasError() || state.Attributes["enable_auto_scale"] != "true" || time.Now().Before(enabledAt) {
					t.Fatalf("expected create to wait for the ASG to be enabled: %v", diags)
				}

				start = time.Now()
				enabledAt = start.Add(tccommon.ReadRetryTimeout + time.Minute)
				_, diags = r.RefreshWithoutUpgrade(t.Context(), state, meta)
				if !diags.HasError() || !strings.Contains(fmt.Sprint(diags), "enabling") || time.Since(start) != tccommon.ReadRetryTimeout {
					t.Fatalf("ordinary refresh took %s, diagnostics: %v", time.Since(start), diags)
				}
			})
		})
	}
}

func TestNodePoolConfigurationFailurePreservesState(t *testing.T) {
	transientMessages := []string{
		"CvmErrorCode: `RequestLimitExceeded.UinLimitExceeded`, CvmErrorMessage: `frequency limit exceeded`",
		"CvmErrorCode: `InternalError.TradeUnknownError`, CvmErrorMessage: `An internal error has occurred. Retry your request, but if the problem persists, contact us with details by posting a message on the Tencent cloud forums.`, CvmRequestId: `test-cvm-request`, InstanceType: `S9.16XLARGE256`.",
	}
	for _, tt := range []struct {
		name       string
		failAction string
		keep       *bool
		update     bool
	}{
		{"create fails waiting for pool", "DescribeClusterNodePoolDetail", common.BoolPtr(false), false},
		{"create fails configuring pool", "ModifyNodePoolInstanceTypes", common.BoolPtr(false), false},
		{"create fails configuring AS", "ModifyLaunchConfigurationAttributes", common.BoolPtr(false), false},
		{"explicit keep", "ModifyLaunchConfigurationAttributes", common.BoolPtr(true), false},
		{"default keep", "ModifyLaunchConfigurationAttributes", nil, false},
		{"existing pool update fails", "ModifyLaunchConfigurationAttributes", common.BoolPtr(false), true},
		{"both configuration writes recover from transient CVM errors", "", common.BoolPtr(false), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wantKeep := tt.keep == nil || *tt.keep
			deleted := false
			failureInjected := false
			createCalls := 0
			configWrites := make(map[string][]string)
			var incompleteDetails []string
			if tt.failAction == "ModifyNodePoolInstanceTypes" {
				// Exercise an empty lookup in the create readiness poll.
				incompleteDetails = []string{`{"Response":{}}`}
			}
			oldTransport := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = oldTransport })
			http.DefaultTransport = tkeTestTransport(func(req *http.Request) (*http.Response, error) {
				action := req.Header.Get("X-TC-Action")
				response := `{"Response":{}}`
				switch action {
				case "CreateClusterNodePool":
					createCalls++
					response = `{"Response":{"NodePoolId":"np-test"}}`
				case "DescribeClusters":
					response = nodePoolTestClusterResponse
				case "DescribeClusterNodePoolDetail":
					if len(incompleteDetails) > 0 {
						response = incompleteDetails[0]
						incompleteDetails = incompleteDetails[1:]
					} else if !deleted {
						response = nodePoolTestDetails("enabled")
					}
				case "ModifyNodePoolInstanceTypes", "ModifyLaunchConfigurationAttributes":
					if tt.failAction == "" {
						body, err := io.ReadAll(req.Body)
						if err != nil {
							return nil, err
						}
						configWrites[action] = append(configWrites[action], string(body))
						if attempt := len(configWrites[action]); attempt <= len(transientMessages) {
							message := transientMessages[attempt-1]
							if action == "ModifyNodePoolInstanceTypes" {
								message = "[TencentCloudSDKError] Code=InvalidParameterValue.CvmConfigurationError, Message=" + message
							}
							response = nodePoolConfigErrorResponse(message)
						}
					}
				case "DescribeClusterInstances":
					response = `{"Response":{"TotalCount":0,"InstanceSet":[]}}`
				case "DescribeLaunchConfigurations", "DescribeAutoScalingGroups", "ModifyClusterNodePool", "ModifyAutoScalingGroup":
				case "DeleteClusterNodePool":
					var body struct {
						ClusterID    string   `json:"ClusterId"`
						NodePoolIDs  []string `json:"NodePoolIds"`
						KeepInstance *bool
					}
					if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
						return nil, err
					}
					if body.ClusterID != "cls-test" || len(body.NodePoolIDs) != 1 || body.NodePoolIDs[0] != "np-test" ||
						body.KeepInstance == nil || *body.KeepInstance != wantKeep {
						t.Errorf("unexpected delete request: %+v, want cls-test#np-test with KeepInstance=%t", body, wantKeep)
					}
					deleted = true
				default:
					return nil, fmt.Errorf("unexpected action %s", action)
				}
				if action == tt.failAction && !failureInjected {
					failureInjected = true
					message := "CvmErrorCode: `InvalidParameterValue.InstanceType`, CvmErrorMessage: injected configuration failure"
					if tt.update {
						message = "CvmErrorCode: `InternalError.Other`, CvmErrorMessage: `injected configuration failure. Retry your request.`"
					}
					response = nodePoolConfigErrorResponse(message)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response)), Request: req}, nil
			})

			meta := tkeTestMeta{client: &connectivity.TencentCloudClient{
				Credential: common.NewCredential("test-id", "test-key"), Region: "ap-shanghai", Protocol: "https", Domain: "example.invalid",
			}}
			launchConfig := map[string]interface{}{
				"instance_type": "S9.LARGE8", "system_disk_size": 50, "key_ids": []interface{}{"skey-test"},
			}
			config := map[string]interface{}{
				"cluster_id": "cls-test", "name": "test", "vpc_id": "vpc-test", "min_size": 0, "max_size": 10,
				"auto_scaling_config": []interface{}{launchConfig},
			}
			if tt.keep != nil {
				config["delete_keep_instance"] = *tt.keep
			}
			r := ResourceTencentCloudKubernetesNodePool()
			var prior *terraform.InstanceState
			if tt.update {
				d := schema.TestResourceDataRaw(t, r.Schema, config)
				d.SetId("cls-test#np-test")
				prior = d.State()
				launchConfig["system_disk_size"] = 80
			}
			ctx := context.Background()
			diff, err := r.Diff(ctx, prior, terraform.NewResourceConfigRaw(config), meta)
			if err != nil || diff == nil || (tt.update && diff.RequiresNew()) {
				t.Fatalf("unexpected diff: %v, error: %v", diff, err)
			}
			state, diags := r.Apply(ctx, prior, diff, meta)
			if tt.failAction == "" {
				if diags.HasError() {
					t.Fatalf("create after transient CVM errors: %v", diags)
				}
				for _, action := range []string{"ModifyNodePoolInstanceTypes", "ModifyLaunchConfigurationAttributes"} {
					requests := configWrites[action]
					if len(requests) != len(transientMessages)+1 {
						t.Fatalf("%s made %d requests, want %d", action, len(requests), len(transientMessages)+1)
					}
					for _, retried := range requests[1:] {
						if retried != requests[0] {
							t.Fatalf("%s changed request on retry: %s, want %s", action, retried, requests[0])
						}
					}
					var body map[string]interface{}
					if err := json.Unmarshal([]byte(requests[0]), &body); err != nil {
						t.Fatal(err)
					}
					if action == "ModifyNodePoolInstanceTypes" && (body["ClusterId"] != "cls-test" || body["NodePoolId"] != "np-test") {
						t.Fatalf("unexpected target for %s: %v", action, body)
					}
					if action == "ModifyLaunchConfigurationAttributes" && body["LaunchConfigurationId"] != "asc-test" {
						t.Fatalf("unexpected target for %s: %v", action, body)
					}
				}
			} else if !diags.HasError() || !strings.Contains(fmt.Sprint(diags), "injected configuration failure") {
				t.Fatalf("expected %s to fail: %v", tt.failAction, diags)
			}
			if !tt.update && createCalls != 1 {
				t.Fatalf("expected one CreateClusterNodePool call, got %d", createCalls)
			}
			if state == nil || state.ID != "cls-test#np-test" || state.Attributes["delete_keep_instance"] != strconv.FormatBool(wantKeep) {
				t.Fatalf("failed apply lost pool ID or delete policy: %#v", state)
			}
			if tt.update && state.Attributes["auto_scaling_config.0.system_disk_size"] != "50" {
				t.Fatal("failed update recorded the unapplied disk size")
			}
			if tt.failAction == "DescribeClusterNodePoolDetail" {
				// After the failed create, the first refresh must wait for both
				// scaling group details and node counts without dropping the pool ID.
				incompleteDetails = []string{
					`{"Response":{"NodePool":{"NodePoolId":"np-test","LifeState":"creating"}}}`,
					`{"Response":{"NodePool":{"NodePoolId":"np-test","LifeState":"creating","LaunchConfigurationId":"asc-test","AutoscalingGroupId":"asg-test","AutoscalingGroupStatus":"enabled","NodeCountSummary":{"AutoscalingAdded":{},"ManuallyAdded":{"Total":0}}}}}`,
				}
			}
			state, diags = r.RefreshWithoutUpgrade(ctx, state, meta)
			if diags.HasError() || state == nil || state.ID != "cls-test#np-test" || state.Attributes["status"] != "normal" {
				t.Fatalf("refresh after failure: state=%#v, diagnostics=%v", state, diags)
			}
			if _, diags = r.Apply(ctx, state, &terraform.InstanceDiff{Destroy: true}, meta); diags.HasError() || !deleted {
				t.Fatalf("destroy after failure: %v", diags)
			}
			if missing, diags := r.RefreshWithoutUpgrade(ctx, state, meta); diags.HasError() || missing != nil {
				t.Fatalf("refresh of deleted pool: state=%#v, diagnostics=%v", missing, diags)
			}
		})
	}
}

func nodePoolConfigErrorResponse(message string) string {
	return fmt.Sprintf(`{"Response":{"Error":{"Code":"InvalidParameterValue.CvmConfigurationError","Message":%q},"RequestId":"test-request"}}`, message)
}
