package pls

import (
	"context"
	"fmt"
	"log"

	tccommon "github.com/tencentcloudstack/terraform-provider-tencentcloud/tencentcloud/common"
	svctag "github.com/tencentcloudstack/terraform-provider-tencentcloud/tencentcloud/services/tag"
	svcvpc "github.com/tencentcloudstack/terraform-provider-tencentcloud/tencentcloud/services/vpc"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/resource"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	vpc "github.com/tencentcloud/tencentcloud-sdk-go/tencentcloud/vpc/v20170312"

	"github.com/tencentcloudstack/terraform-provider-tencentcloud/tencentcloud/internal/helper"
)

func ResourceTencentCloudVpcEndPoint() *schema.Resource {
	return &schema.Resource{
		Create: resourceTencentCloudVpcEndPointCreate,
		Read:   resourceTencentCloudVpcEndPointRead,
		Update: resourceTencentCloudVpcEndPointUpdate,
		Delete: resourceTencentCloudVpcEndPointDelete,
		Importer: &schema.ResourceImporter{
			State: schema.ImportStatePassthrough,
		},
		Schema: map[string]*schema.Schema{
			"vpc_id": {
				Required:    true,
				Type:        schema.TypeString,
				Description: "ID of vpc instance.",
			},

			"subnet_id": {
				Required:    true,
				Type:        schema.TypeString,
				Description: "ID of subnet instance.",
			},

			"end_point_name": {
				Required:    true,
				Type:        schema.TypeString,
				Description: "Name of endpoint.",
			},

			"end_point_service_id": {
				Required:    true,
				Type:        schema.TypeString,
				Description: "ID of endpoint service.",
			},

			"end_point_vip": {
				Optional:    true,
				Computed:    true,
				Type:        schema.TypeString,
				Description: "VIP of endpoint ip.",
			},

			"security_groups_ids": {
				Optional:    true,
				Type:        schema.TypeList,
				Computed:    true,
				Elem:        &schema.Schema{Type: schema.TypeString},
				Description: "Ordered security groups associated with the endpoint.",
			},

			"end_point_owner": {
				Computed:    true,
				Type:        schema.TypeString,
				Description: "APPID.",
			},

			"state": {
				Computed:    true,
				Type:        schema.TypeString,
				Description: "state of end point.",
			},

			"create_time": {
				Computed:    true,
				Type:        schema.TypeString,
				Description: "Create Time.",
			},

			"cdc_id": {
				Type:        schema.TypeString,
				Computed:    true,
				Description: "CDC instance ID.",
			},

			"tags": {
				Type:        schema.TypeMap,
				Optional:    true,
				Elem:        &schema.Schema{Type: schema.TypeString},
				Description: "Tags of endpoint.",
			},
		},
	}
}

const vpcEndPointTagPrefix = "vpce"

type endPointTagService interface {
	ModifyTags(ctx context.Context, resourceName string, replaceTags map[string]string, deleteKeys []string) error
}

func endPointTagsToSDK(tags map[string]string) []*vpc.Tag {
	result := make([]*vpc.Tag, 0, len(tags))
	for k, v := range tags {
		key := k
		value := v
		result = append(result, &vpc.Tag{
			Key:   &key,
			Value: &value,
		})
	}
	return result
}

func modifyVpcEndPointTags(
	ctx context.Context,
	tagService endPointTagService,
	region string,
	endPointId string,
	oldTags, newTags map[string]interface{},
) error {
	replaceTags, deleteTags := svctag.DiffTags(oldTags, newTags)
	if len(replaceTags) == 0 && len(deleteTags) == 0 {
		return nil
	}
	resourceName := fmt.Sprintf("qcs::vpc:%s:uin/:%s/%s", region, vpcEndPointTagPrefix, endPointId)
	return tagService.ModifyTags(ctx, resourceName, replaceTags, deleteTags)
}

func resourceTencentCloudVpcEndPointCreate(d *schema.ResourceData, meta interface{}) error {
	defer tccommon.LogElapsed("resource.tencentcloud_vpc_end_point.create")()
	defer tccommon.InconsistentCheck(d, meta)()

	logId := tccommon.GetLogId(tccommon.ContextNil)

	var (
		request    = vpc.NewCreateVpcEndPointRequest()
		response   = vpc.NewCreateVpcEndPointResponse()
		endPointId string
	)
	if v, ok := d.GetOk("vpc_id"); ok {
		request.VpcId = helper.String(v.(string))
	}

	if v, ok := d.GetOk("subnet_id"); ok {
		request.SubnetId = helper.String(v.(string))
	}

	if v, ok := d.GetOk("end_point_name"); ok {
		request.EndPointName = helper.String(v.(string))
	}

	if v, ok := d.GetOk("end_point_service_id"); ok {
		request.EndPointServiceId = helper.String(v.(string))
	}

	if v, ok := d.GetOk("end_point_vip"); ok {
		request.EndPointVip = helper.String(v.(string))
	}

	if tags := helper.GetTags(d, "tags"); len(tags) > 0 {
		request.Tags = endPointTagsToSDK(tags)
	}

	err := resource.Retry(tccommon.WriteRetryTimeout, func() *resource.RetryError {
		result, e := meta.(tccommon.ProviderMeta).GetAPIV3Conn().UseVpcClient().CreateVpcEndPoint(request)
		if e != nil {
			return tccommon.RetryError(e)
		} else {
			log.Printf("[DEBUG]%s api[%s] success, request body [%s], response body [%s]\n", logId, request.GetAction(), request.ToJsonString(), result.ToJsonString())
		}

		if result == nil || result.Response == nil || result.Response.EndPoint == nil {
			return resource.NonRetryableError(fmt.Errorf("Create vpc endPoint failed, Response is nil."))
		}

		response = result
		return nil
	})

	if err != nil {
		log.Printf("[CRITAL]%s create vpc endPoint failed, reason:%+v", logId, err)
		return err
	}

	if response.Response.EndPoint.EndPointId == nil {
		return fmt.Errorf("EndPointId is nil.")
	}

	endPointId = *response.Response.EndPoint.EndPointId
	d.SetId(endPointId)

	if v, ok := d.GetOk("security_groups_ids"); ok {
		request := vpc.NewModifyVpcEndPointAttributeRequest()
		request.EndPointId = helper.String(endPointId)
		request.SecurityGroupIds = helper.InterfacesStringsPoint(v.([]interface{}))

		err := resource.Retry(tccommon.WriteRetryTimeout, func() *resource.RetryError {
			result, e := meta.(tccommon.ProviderMeta).GetAPIV3Conn().UseVpcClient().ModifyVpcEndPointAttribute(request)
			if e != nil {
				return tccommon.RetryError(e)
			} else {
				log.Printf("[DEBUG]%s api[%s] success, request body [%s], response body [%s]\n", logId, request.GetAction(), request.ToJsonString(), result.ToJsonString())
			}
			return nil
		})
		if err != nil {
			log.Printf("[CRITAL]%s create vpc endPoint failed, reason:%+v", logId, err)
			return err
		}

	}
	return resourceTencentCloudVpcEndPointRead(d, meta)
}

func resourceTencentCloudVpcEndPointRead(d *schema.ResourceData, meta interface{}) error {
	defer tccommon.LogElapsed("resource.tencentcloud_vpc_end_point.read")()
	defer tccommon.InconsistentCheck(d, meta)()

	logId := tccommon.GetLogId(tccommon.ContextNil)

	ctx := context.WithValue(context.TODO(), tccommon.LogIdKey, logId)

	service := svcvpc.NewVpcService(meta.(tccommon.ProviderMeta).GetAPIV3Conn())

	endPointId := d.Id()

	endPoint, err := service.DescribeVpcEndPointById(ctx, endPointId)
	if err != nil {
		return err
	}

	if endPoint == nil {
		d.SetId("")
		return fmt.Errorf("resource `track` %s does not exist", d.Id())
	}

	if endPoint.VpcId != nil {
		_ = d.Set("vpc_id", endPoint.VpcId)
	}

	if endPoint.SubnetId != nil {
		_ = d.Set("subnet_id", endPoint.SubnetId)
	}

	if endPoint.EndPointName != nil {
		_ = d.Set("end_point_name", endPoint.EndPointName)
	}

	if endPoint.EndPointServiceId != nil {
		_ = d.Set("end_point_service_id", endPoint.EndPointServiceId)
	}

	if endPoint.EndPointVip != nil {
		_ = d.Set("end_point_vip", endPoint.EndPointVip)
	}

	if endPoint.EndPointOwner != nil {
		_ = d.Set("end_point_owner", endPoint.EndPointOwner)
	}

	if endPoint.State != nil {
		_ = d.Set("state", endPoint.State)
	}

	if endPoint.CreateTime != nil {
		_ = d.Set("create_time", endPoint.CreateTime)
	}

	if endPoint.GroupSet != nil {
		_ = d.Set("security_groups_ids", endPoint.GroupSet)
	}

	if endPoint.CdcId != nil {
		_ = d.Set("cdc_id", endPoint.CdcId)
	}

	conn := meta.(tccommon.ProviderMeta).GetAPIV3Conn()
	tagService := svctag.NewTagService(conn)
	tags, err := readVpcEndPointTags(endPoint.TagSet, func(prefix string) (map[string]string, error) {
		return tagService.DescribeResourceTags(ctx, "vpc", prefix, conn.Region, endPointId)
	})
	if err != nil {
		return err
	}
	return d.Set("tags", tags)
}

func readVpcEndPointTags(tagSet []*vpc.Tag, lookup func(string) (map[string]string, error)) (map[string]string, error) {
	// An omitted TagSet needs a lookup; an explicit empty list clears stale tags.
	if tagSet == nil {
		tags, err := lookup(vpcEndPointTagPrefix)
		if err != nil || tags != nil {
			return tags, err
		}
	}
	tags := make(map[string]string, len(tagSet))
	for _, tag := range tagSet {
		if tag == nil || tag.Key == nil || tag.Value == nil {
			return nil, fmt.Errorf("invalid tag in DescribeVpcEndPoint response")
		}
		tags[*tag.Key] = *tag.Value
	}
	return tags, nil
}

func resourceTencentCloudVpcEndPointUpdate(d *schema.ResourceData, meta interface{}) error {
	defer tccommon.LogElapsed("resource.tencentcloud_vpc_end_point.update")()
	defer tccommon.InconsistentCheck(d, meta)()

	logId := tccommon.GetLogId(tccommon.ContextNil)
	ctx := context.WithValue(context.TODO(), tccommon.LogIdKey, logId)

	request := vpc.NewModifyVpcEndPointAttributeRequest()

	endPointId := d.Id()

	request.EndPointId = &endPointId

	unsupportedUpdateFields := []string{
		"vpc_id",
		"subnet_id",
		"end_point_service_id",
		"end_point_vip",
	}
	for _, field := range unsupportedUpdateFields {
		if d.HasChange(field) {
			return fmt.Errorf("tencentcloud_vpc_end_point update on %s is not support yet", field)
		}
	}

	if d.HasChange("end_point_name") || d.HasChange("security_groups_ids") {
		if v, ok := d.GetOk("end_point_name"); ok {
			request.EndPointName = helper.String(v.(string))
		}

		if v, ok := d.GetOk("security_groups_ids"); ok {
			request.SecurityGroupIds = helper.InterfacesStringsPoint(v.([]interface{}))
		}

		err := resource.Retry(tccommon.WriteRetryTimeout, func() *resource.RetryError {
			result, e := meta.(tccommon.ProviderMeta).GetAPIV3Conn().UseVpcClient().ModifyVpcEndPointAttribute(request)
			if e != nil {
				return tccommon.RetryError(e)
			} else {
				log.Printf("[DEBUG]%s api[%s] success, request body [%s], response body [%s]\n", logId, request.GetAction(), request.ToJsonString(), result.ToJsonString())
			}

			return nil
		})

		if err != nil {
			log.Printf("[CRITAL]%s create vpc endPoint failed, reason:%+v", logId, err)
			return err
		}
	}

	if d.HasChange("tags") {
		oldTags, newTags := d.GetChange("tags")
		tagService := svctag.NewTagService(meta.(tccommon.ProviderMeta).GetAPIV3Conn())
		region := meta.(tccommon.ProviderMeta).GetAPIV3Conn().Region
		if err := modifyVpcEndPointTags(ctx, &tagService, region, endPointId, oldTags.(map[string]interface{}), newTags.(map[string]interface{})); err != nil {
			return err
		}
	}

	return resourceTencentCloudVpcEndPointRead(d, meta)
}

func resourceTencentCloudVpcEndPointDelete(d *schema.ResourceData, meta interface{}) error {
	defer tccommon.LogElapsed("resource.tencentcloud_vpc_end_point.delete")()
	defer tccommon.InconsistentCheck(d, meta)()

	logId := tccommon.GetLogId(tccommon.ContextNil)
	ctx := context.WithValue(context.TODO(), tccommon.LogIdKey, logId)

	service := svcvpc.NewVpcService(meta.(tccommon.ProviderMeta).GetAPIV3Conn())
	endPointId := d.Id()

	if err := service.DeleteVpcEndPointById(ctx, endPointId); err != nil {
		return nil
	}

	return nil
}
