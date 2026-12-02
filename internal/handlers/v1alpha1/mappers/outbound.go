package mappers

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	svcmodel "github.com/kubev2v/migration-planner/internal/model"

	api "github.com/kubev2v/migration-planner/api/v1alpha1"
	agentAPI "github.com/kubev2v/migration-planner/api/v1alpha1/agent"
	"github.com/kubev2v/migration-planner/internal/service"
	"github.com/kubev2v/migration-planner/internal/service/mappers"
	"github.com/kubev2v/migration-planner/internal/store/model"
	"github.com/kubev2v/migration-planner/internal/util"
	"github.com/kubev2v/migration-planner/pkg/estimations/complexity"
	"github.com/kubev2v/migration-planner/pkg/estimations/engines"
	"github.com/kubev2v/migration-planner/pkg/estimations/estimation"
	"github.com/kubev2v/migration-planner/pkg/version"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// normalizeDomainInventory converts a structured domain inventory to the API
// model and normalizes nil collections so the response is free of null values.
func normalizeDomainInventory(inv svcmodel.Inventory) api.Inventory {
	inventory := InventoryToAPI(inv)
	if inventory.Clusters == nil {
		inventory.Clusters = map[string]api.InventoryData{}
	}
	normalizeInventoryData(inventory.Vcenter)
	for clusterID, data := range inventory.Clusters {
		normalizeInventoryData(&data)
		inventory.Clusters[clusterID] = data
	}
	return inventory
}

func normalizeInventoryData(data *api.InventoryData) {
	if data == nil {
		return
	}

	// Normalize Infra fields
	if data.Infra.Datastores == nil {
		data.Infra.Datastores = []api.Datastore{}
	}
	if data.Infra.Networks == nil {
		data.Infra.Networks = []api.Network{}
	}
	if data.Infra.HostPowerStates == nil {
		data.Infra.HostPowerStates = map[string]int{}
	}

	// Normalize VMs fields
	if data.Vms.PowerStates == nil {
		data.Vms.PowerStates = map[string]int{}
	}
	if data.Vms.MigrationWarnings == nil {
		data.Vms.MigrationWarnings = api.MigrationIssues{}
	}
	if data.Vms.NotMigratableReasons == nil {
		data.Vms.NotMigratableReasons = api.MigrationIssues{}
	}
	if data.Vms.OsInfo == nil {
		data.Vms.OsInfo = &map[string]api.OsInfo{}
	}
	if data.Vms.DiskSizeTier == nil {
		data.Vms.DiskSizeTier = &map[string]api.DiskSizeTierSummary{}
	}
	if data.Vms.DiskTypes == nil {
		data.Vms.DiskTypes = &map[string]api.DiskTypeSummary{}
	}
	if data.Vms.DistributionByCpuTier == nil {
		data.Vms.DistributionByCpuTier = &map[string]int{}
	}
	if data.Vms.DistributionByMemoryTier == nil {
		data.Vms.DistributionByMemoryTier = &map[string]int{}
	}
	if data.Vms.DistributionByNicCount == nil {
		data.Vms.DistributionByNicCount = &map[string]int{}
	}
	if data.Vms.DistributionByComplexity == nil {
		data.Vms.DistributionByComplexity = &map[string]int{}
	}
}

func SourceToApi(s model.Source) (api.Source, error) {
	source := api.Source{
		Id:         s.ID,
		Inventory:  nil,
		CreatedAt:  s.CreatedAt,
		UpdatedAt:  s.UpdatedAt,
		OnPremises: s.OnPremises,
		Name:       s.Name,
	}

	if s.UpdateType != "" {
		ut := api.SourceUpdateType(s.UpdateType)
		source.UpdateType = &ut
	}

	if len(s.Inventory) > 0 {
		v := util.GetInventoryVersion(s.Inventory)
		switch v {
		case model.InventoryVersionV1:
			i := api.InventoryData{}
			if err := json.Unmarshal(s.Inventory, &i); err != nil {
				return api.Source{}, fmt.Errorf("failed to unmarshal v1 inventory: %w", err)
			}
			if i.Vcenter == nil {
				return api.Source{}, fmt.Errorf("v1 inventory missing vcenter data")
			}
			// Normalize to prevent null values from database
			normalizeInventoryData(&i)
			source.Inventory = &api.Inventory{
				Vcenter:   &i,
				VcenterId: i.Vcenter.Id,
				Clusters:  map[string]api.InventoryData{},
			}
		default:
			v2 := api.Inventory{}
			if err := json.Unmarshal(s.Inventory, &v2); err != nil {
				return api.Source{}, fmt.Errorf("failed to unmarshal v2 inventory: %w", err)
			}
			// Ensure clusters map is never nil (fix for null values from database)
			if v2.Clusters == nil {
				v2.Clusters = make(map[string]api.InventoryData)
			}
			// Normalize vcenter and all cluster inventories to prevent null values
			if v2.Vcenter != nil {
				normalizeInventoryData(v2.Vcenter)
			}
			for clusterID, clusterData := range v2.Clusters {
				normalizeInventoryData(&clusterData)
				v2.Clusters[clusterID] = clusterData
			}
			source.Inventory = &v2
		}
	}

	if len(s.Labels) > 0 {
		labels := make([]api.Label, 0, len(s.Labels))
		for _, label := range s.Labels {
			labels = append(labels, api.Label{Key: label.Key, Value: label.Value})
		}
		source.Labels = &labels
	}

	// Map ImageInfra fields to API infra
	source.Infra = &struct {
		Proxy        *api.AgentProxy            `json:"proxy,omitempty"`
		SshPublicKey *api.ValidatedSSHPublicKey `json:"sshPublicKey" validate:"omitnil,ssh_key"`
		VmNetwork    *api.VmNetwork             `json:"vmNetwork,omitempty"`
	}{}

	// Map proxy fields
	if s.ImageInfra.HttpProxyUrl != "" || s.ImageInfra.HttpsProxyUrl != "" || s.ImageInfra.NoProxyDomains != "" {
		source.Infra.Proxy = &api.AgentProxy{}
		if s.ImageInfra.HttpProxyUrl != "" {
			source.Infra.Proxy.HttpUrl = &s.ImageInfra.HttpProxyUrl
		}
		if s.ImageInfra.HttpsProxyUrl != "" {
			source.Infra.Proxy.HttpsUrl = &s.ImageInfra.HttpsProxyUrl
		}
		if s.ImageInfra.NoProxyDomains != "" {
			source.Infra.Proxy.NoProxy = &s.ImageInfra.NoProxyDomains
		}
	}

	// Map SSH public key
	if s.ImageInfra.SshPublicKey != "" {
		source.Infra.SshPublicKey = &s.ImageInfra.SshPublicKey
	}

	// Map VM network fields
	if s.ImageInfra.IpAddress != "" || s.ImageInfra.SubnetMask != "" || s.ImageInfra.DefaultGateway != "" || s.ImageInfra.Dns != "" {
		source.Infra.VmNetwork = &api.VmNetwork{
			Ipv4: &api.Ipv4Config{
				IpAddress:      s.ImageInfra.IpAddress,
				SubnetMask:     s.ImageInfra.SubnetMask,
				DefaultGateway: s.ImageInfra.DefaultGateway,
				Dns:            s.ImageInfra.Dns,
			},
		}
	}

	// Map agent version and warning (agent-reported with OVA-download stamp
	// as fallback), and whether an in-place update is supported at all.
	current := service.KnownApplianceVersion(&s)
	if current != "" {
		source.AgentVersion = &current
	}
	if warning := service.CheckAgentVersionWarning(&s); warning != nil {
		source.AgentVersionWarning = warning
	}
	supported := version.IsUpdateSupported(current, version.MinApplianceVersion())
	source.ApplianceUpdateSupported = &supported

	// We are mapping only the first agent based on created_at timestamp and ignore the rest for now.
	// TODO:
	// Remark: If multiple agents are deployed, we pass only the first one based on created_at timestamp
	// while other agents in up-to-date states exists.
	// Which one should be presented in the API response?
	if len(s.Agents) == 0 {
		return source, nil
	}

	slices.SortFunc(s.Agents, func(a model.Agent, b model.Agent) int {
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return 0
	})
	agent := AgentToApi(s.Agents[0])
	source.Agent = &agent

	return source, nil
}

func SourceListToApi(sources ...model.SourceList) api.SourceList {
	sourceList := []api.Source{}
	for _, source := range sources {
		for _, s := range source {
			apiSource, err := SourceToApi(s)
			if err != nil {
				continue
			}
			sourceList = append(sourceList, apiSource)
		}
	}
	return sourceList
}

func SourceInventoryToApi(si model.SourceSubsetInventory) (agentAPI.SourceSubset, error) {
	// Convert UUIDs to openapi_types.UUID pointers
	id := openapi_types.UUID(si.ID)
	sourceId := openapi_types.UUID(si.SourceID)
	name := si.Name
	vcenterId := si.VCenterID
	vmsCount := si.VMsCount

	subset := agentAPI.SourceSubset{
		Id:        &id,
		Name:      &name,
		SourceId:  &sourceId,
		VcenterId: &vcenterId,
		VmsCount:  &vmsCount,
		CreatedAt: &si.CreatedAt,
		UpdatedAt: &si.UpdatedAt,
	}

	// Set updateType
	updateType := agentAPI.SourceSubsetUpdateType(si.UpdateType)
	subset.UpdateType = &updateType

	// Unmarshal inventory
	if len(si.Inventory) > 0 {
		var inventory api.Inventory
		if err := json.Unmarshal(si.Inventory, &inventory); err != nil {
			return agentAPI.SourceSubset{}, fmt.Errorf("failed to unmarshal inventory: %w", err)
		}
		subset.Inventory = &inventory
	}

	return subset, nil
}

func sourceTypeToApi(t string) api.AssessmentV2SummarySourceType {
	// todo: to be changed to return SourceType
	var sourceType api.AssessmentV2SummarySourceType

	switch t {
	case service.SourceTypeAgent:
		sourceType = api.AssessmentV2SummarySourceTypeSource
	case service.SourceTypeRvtools:
		sourceType = api.AssessmentV2SummarySourceTypeRvtools
	case service.SourceTypeInventory:
		sourceType = api.AssessmentV2SummarySourceTypeInventory
	}

	return sourceType
}

func AgentToApi(a model.Agent) api.Agent {
	return api.Agent{
		Id:            a.ID,
		Status:        api.StringToAgentStatus(a.Status),
		StatusInfo:    a.StatusInfo,
		CreatedAt:     a.CreatedAt,
		UpdatedAt:     a.UpdatedAt,
		CredentialUrl: a.CredUrl,
		Version:       a.Version,
	}
}

func AssessmentToApi(a svcmodel.Assessment) api.Assessment {
	assessment := api.Assessment{
		Id:             a.ID,
		Name:           a.Name,
		OwnerFirstName: a.OwnerFirstName,
		OwnerLastName:  a.OwnerLastName,
		CreatedAt:      a.CreatedAt,
	}

	assessment.Snapshots = buildSnapshots(a.MainInventory, a.SubsetInventories)

	// Set source type based on source field
	sourceType := api.AssessmentSourceType(a.SourceType)
	assessment.SourceType = sourceType
	assessment.SourceId = a.SourceID

	if len(a.Permissions) > 0 {
		perms := make([]api.AssessmentPermissions, len(a.Permissions))
		for i, p := range a.Permissions {
			perms[i] = api.AssessmentPermissions(p)
		}
		assessment.Permissions = &perms
	}

	assessment.Sharing = sharingToApi(a.Sharing)

	return assessment
}

func buildSnapshots(mainInventory svcmodel.AssessmentInventory, subsetInventories []svcmodel.AssessmentInventory) []api.Snapshot {
	if mainInventory.Inventory.Clusters == nil && mainInventory.Inventory.Vcenter == nil {
		return []api.Snapshot{}
	}

	var subsets []api.AssessmentSubsetInventory
	for _, inv := range subsetInventories {
		subsets = append(subsets, api.AssessmentSubsetInventory{
			Id:        inv.ID,
			Name:      inv.Name,
			VcenterId: inv.VCenterID,
			VmsCount:  inv.VMsCount,
			CreatedAt: inv.CreatedAt,
			Inventory: normalizeDomainInventory(inv.Inventory),
		})
	}

	snapshot := api.Snapshot{
		CreatedAt: mainInventory.CreatedAt,
		Inventory: normalizeDomainInventory(mainInventory.Inventory),
	}
	if len(subsets) > 0 {
		snapshot.SubsetInventories = &subsets
	}
	return []api.Snapshot{snapshot}
}

// sharingToApi converts domain sharing to the API representation.
func sharingToApi(s *svcmodel.Sharing) *api.AssessmentSharing {
	if s == nil {
		return nil
	}
	sharing := api.AssessmentSharing{
		IsShared:   s.IsShared,
		SharedWith: make([]api.SharingSubject, len(s.SharedWith)),
	}
	for i, sub := range s.SharedWith {
		sharing.SharedWith[i] = api.SharingSubject{Type: sub.Type, Id: sub.ID, Name: sub.Name}
	}
	if s.SharedBy != nil {
		sharing.SharedBy = &api.SharingSubject{Type: s.SharedBy.Type, Id: s.SharedBy.ID, Name: s.SharedBy.Name}
	}
	return &sharing
}

func AssessmentListToApi(assessments []svcmodel.AssessmentSummary) (api.AssessmentList, error) {
	result := make(api.AssessmentList, len(assessments))
	for i, assessment := range assessments {
		result[i] = api.Assessment{
			Id: assessment.ID, Name: assessment.Name, CreatedAt: assessment.CreatedAt,
			OwnerFirstName: assessment.OwnerFirstName, OwnerLastName: assessment.OwnerLastName,
			SourceType: api.AssessmentSourceType(assessment.SourceType), SourceId: assessment.SourceID,
			Snapshots: []api.Snapshot{}, Sharing: sharingToApi(assessment.Sharing),
		}
		inventory := api.Inventory{
			Clusters: map[string]api.InventoryData{},
			Vcenter: &api.InventoryData{
				Infra: api.Infra{
					TotalHosts: assessment.HostsCount,
					Networks:   make([]api.Network, assessment.NetworksCount),
					Datastores: make([]api.Datastore, assessment.DatastoresCount),
				},
				Vms: api.VMs{Total: assessment.VMsCount},
			},
		}
		// Network constraints require name and type
		for j := range inventory.Vcenter.Infra.Networks {
			inventory.Vcenter.Infra.Networks[j] = api.Network{
				Type: api.Unsupported,
				Name: "unknown",
			}
		}
		normalizeInventoryData(inventory.Vcenter)
		result[i].Snapshots = []api.Snapshot{{
			CreatedAt: assessment.CreatedAt,
			Inventory: inventory,
		}}
		if len(assessment.Permissions) > 0 {
			permissions := make([]api.AssessmentPermissions, len(assessment.Permissions))
			for j, permission := range assessment.Permissions {
				permissions[j] = api.AssessmentPermissions(permission)
			}
			result[i].Permissions = &permissions
		}
	}
	return result, nil
}

func AssessmentToV2API(assessment *svcmodel.Assessment) (api.AssessmentV2, error) {
	vcenters := make([]api.SubResource, 0, len(assessment.SubsetInventories))
	switch assessment.SourceType {
	case service.SourceTypeRvtools:
		for _, inv := range assessment.SubsetInventories {
			vcenters = append(vcenters, api.SubResource{
				Id: inv.VCenterID,
			})
		}
	default:
		vcenters = append(vcenters, api.SubResource{
			Id: assessment.MainInventory.VCenterID,
		})
	}

	data := InventoryToV2API(assessment.MainInventory)

	return api.AssessmentV2{
		Data:     data,
		Vcenters: vcenters,
	}, nil
}

func AssessmentTransactionToAPI(transaction svcmodel.AssessmentTransaction, jobs []mappers.JobForm) api.AssessmentTransaction {
	files := make([]api.TransactionFile, len(jobs))
	for i, job := range jobs {
		files[i] = api.TransactionFile{
			Filename: job.Filename,
			Job:      *job.ToAPIJob(),
		}
	}

	return api.AssessmentTransaction{
		AssessmentId: transaction.AssessmentID,
		TxId:         transaction.ID,
		Files:        &files,
	}
}

func AssessmentSummaryToApi(a svcmodel.AssessmentSummary) api.AssessmentV2Summary {
	result := api.AssessmentV2Summary{
		Id:             a.ID,
		Name:           a.Name,
		CreatedAt:      a.CreatedAt,
		OwnerFirstName: a.OwnerFirstName,
		OwnerLastName:  a.OwnerLastName,
		SourceId:       a.SourceID,
	}

	result.SourceType = sourceTypeToApi(a.SourceType)
	result.VmsCount = a.VMsCount
	result.HostsCount = a.HostsCount
	result.NetworksCount = a.NetworksCount
	result.DatastoresCount = a.DatastoresCount

	if len(a.Permissions) > 0 {
		permissions := make([]api.AssessmentV2SummaryPermissions, len(a.Permissions))
		for i, permission := range a.Permissions {
			permissions[i] = api.AssessmentV2SummaryPermissions(permission)
		}
		result.Permissions = &permissions
	}

	result.Sharing = sharingToApi(a.Sharing)

	return result
}

func AssessmentClustersToAPI(clusters map[string]svcmodel.InventoryData) []api.SubResource {
	result := make([]api.SubResource, 0, len(clusters))
	for id := range clusters {
		result = append(result, api.SubResource{Id: id})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Id < result[j].Id })
	return result
}

func InventoryToV2API(ai svcmodel.AssessmentInventory) api.InventoryV2 {
	result := api.InventoryV2{
		Id:             ai.VCenterID,
		CreatedAt:      &ai.CreatedAt,
		CollectionTime: ai.Inventory.CollectionTime,
		VcenterVersion: ai.Inventory.VcenterVersion,
	}

	if ai.Inventory.Vcenter != nil {
		result.Data = inventoryDataToAPI(*ai.Inventory.Vcenter)
	}

	normalizeInventoryData(&result.Data)

	return result
}

func ClusterRequirementsResponseFormToAPI(form api.ClusterRequirementsResponse) api.ClusterRequirementsResponse {
	// The form is already the API type, just return it directly
	return form
}

func ClusterRequirementsInputFormToAPI(form mappers.ClusterRequirementsInputForm) api.ClusterRequirementsStoredInput {
	response := api.ClusterRequirementsStoredInput{
		ClusterId: form.ClusterID,
	}

	if form.CpuOverCommitRatio != nil {
		response.CpuOverCommitRatio = (*api.ClusterRequirementsStoredInputCpuOverCommitRatio)(form.CpuOverCommitRatio)
	}
	if form.MemoryOverCommitRatio != nil {
		response.MemoryOverCommitRatio = (*api.ClusterRequirementsStoredInputMemoryOverCommitRatio)(form.MemoryOverCommitRatio)
	}
	response.WorkerNodeCPU = form.WorkerNodeCPU
	response.WorkerNodeThreads = form.WorkerNodeThreads
	response.WorkerNodeMemory = form.WorkerNodeMemory
	response.ControlPlaneSchedulable = form.ControlPlaneSchedulable
	response.ControlPlaneCPU = form.ControlPlaneCPU
	response.ControlPlaneMemory = form.ControlPlaneMemory
	if form.ControlPlaneNodeCount != nil {
		count := api.ClusterRequirementsStoredInputControlPlaneNodeCount(*form.ControlPlaneNodeCount)
		response.ControlPlaneNodeCount = &count
	}
	response.HostedControlPlane = form.HostedControlPlane
	response.CompactMode = form.CompactMode

	return response
}

// MigrationComplexityResultToAPI converts the service result to the API response type.
func MigrationComplexityResultToAPI(result service.MigrationComplexityResult) api.MigrationComplexityResponse {
	byDisk := make([]api.ComplexityDiskScoreEntry, len(result.ComplexityByDisk))
	for i, entry := range result.ComplexityByDisk {
		byDisk[i] = api.ComplexityDiskScoreEntry{
			Score:       entry.Score,
			VmCount:     entry.VMCount,
			TotalSizeTB: entry.TotalSizeTB,
		}
	}

	byOS := make([]api.ComplexityOSScoreEntry, len(result.ComplexityByOS))
	for i, entry := range result.ComplexityByOS {
		byOS[i] = api.ComplexityOSScoreEntry{
			Score:   entry.Score,
			VmCount: entry.VMCount,
		}
	}

	byOSName := make([]api.ComplexityOSNameEntry, len(result.ComplexityByOSName))
	for i, entry := range result.ComplexityByOSName {
		byOSName[i] = api.ComplexityOSNameEntry{
			OsName:  entry.Name,
			Score:   entry.Score,
			VmCount: entry.VMCount,
		}
	}

	return api.MigrationComplexityResponse{
		ComplexityByDisk:   byDisk,
		ComplexityByOS:     byOS,
		ComplexityByOSName: byOSName,
		DiskSizeRatings:    result.DiskSizeRatings,
		OsRatings:          result.OSRatings,
	}
}

// MigrationEstimationResultToAPI converts the schema-keyed service result map to the API response.
func MigrationEstimationResultToAPI(
	results map[engines.Schema]*service.MigrationAssessmentResult,
	estimationCtx *service.EstimationContext,
) api.MigrationEstimationResponse {
	estimation := make(map[string]api.SchemaEstimationResult, len(results))
	for schema, result := range results {
		estimation[string(schema)] = schemaResultToAPI(result)
	}

	var ctx api.EstimationContext
	if estimationCtx != nil {
		params := paramMapToAPI(estimationCtx.BaseParams)
		schemas := make([]string, len(estimationCtx.Schemas))
		for i, s := range estimationCtx.Schemas {
			schemas[i] = string(s)
		}
		ctx = api.EstimationContext{Schemas: &schemas, Params: &params}
	}

	return api.MigrationEstimationResponse{
		Estimation:        estimation,
		EstimationContext: ctx,
	}
}

// paramMapToAPI converts a slice of estimation.Param to the map[string]float32 used in EstimationContext.
func paramMapToAPI(params []estimation.Param) map[string]float32 {
	m := make(map[string]float32, len(params))
	for _, p := range params {
		if v, ok := util.AnyToFloat32(p.Value); ok {
			m[p.Key] = v
		}
	}
	return m
}

func schemaResultToAPI(result *service.MigrationAssessmentResult) api.SchemaEstimationResult {
	breakdown := make(map[string]api.EstimationDetail, len(result.Breakdown))
	for name, est := range result.Breakdown {
		breakdown[name] = estimationDetailToAPI(est)
	}
	return api.SchemaEstimationResult{
		MinTotalDuration: result.MinTotalDuration.String(),
		MaxTotalDuration: result.MaxTotalDuration.String(),
		Breakdown:        breakdown,
	}
}

// OsDiskEstimationResultToAPI maps the OsDisk complexity buckets, per-bucket estimation
// results, estimation context, and complexity matrix into the API response.
func OsDiskEstimationResultToAPI(
	buckets []complexity.OSDiskEntry,
	estimations map[int]map[string]*service.MigrationAssessmentResult,
	estimationCtx *service.EstimationContext,
	complexityMatrix map[complexity.Score]map[complexity.Score]complexity.Score,
) api.MigrationEstimationByComplexityResponse {
	entries := make([]api.OsDiskEstimationEntry, len(buckets))
	for i, b := range buckets {
		entry := api.OsDiskEstimationEntry{
			Score:           b.Score,
			VmCount:         b.VMCount,
			TotalDiskSizeTB: float32(b.TotalSizeTB),
		}
		if schemaResults, ok := estimations[b.Score]; ok {
			apiEst := make(map[string]api.SchemaEstimationResult, len(schemaResults))
			for schema, r := range schemaResults {
				apiEst[schema] = schemaResultToAPI(r)
			}
			entry.Estimation = &apiEst
		}
		entries[i] = entry
	}

	matrix := make(map[string]map[string]int, len(complexityMatrix))
	for osScore, diskMap := range complexityMatrix {
		inner := make(map[string]int, len(diskMap))
		for diskScore, combined := range diskMap {
			inner[fmt.Sprintf("%d", diskScore)] = combined
		}
		matrix[fmt.Sprintf("%d", osScore)] = inner
	}

	var ctx *api.EstimationContext
	if estimationCtx != nil {
		params := paramMapToAPI(estimationCtx.BaseParams)
		schemas := make([]string, len(estimationCtx.Schemas))
		for i, s := range estimationCtx.Schemas {
			schemas[i] = string(s)
		}
		ctx = &api.EstimationContext{Schemas: &schemas, Params: &params}
	}

	return api.MigrationEstimationByComplexityResponse{
		ComplexityByOsDisk: entries,
		ComplexityMatrix:   matrix,
		EstimationContext:  ctx,
	}
}

func EnhancementDataModelToAPI(m *model.AssessmentEnhancementData) api.EnhancementData {
	var data api.EnhancementData

	if m.DeployedEnvEnvironment != nil {
		env := api.DeployedEnvironmentInputEnvironment(*m.DeployedEnvEnvironment)
		data.DeployedEnvironment = &api.DeployedEnvironmentInput{Environment: &env}
	}

	if m.VMwareVerPerpetualLicensesCount != nil || m.VMwareVerCoresLicensingCount != nil ||
		m.VMwareVerEnvironmentCount != nil || m.VMwareVerOtherNodesCount != nil {
		data.VmwareVersionCounts = &api.VMwareVersionCountsInput{
			PerpetualLicensesCount: m.VMwareVerPerpetualLicensesCount,
			CoresLicensingCount:    m.VMwareVerCoresLicensingCount,
			EnvironmentCount:       m.VMwareVerEnvironmentCount,
			OtherNodesCount:        m.VMwareVerOtherNodesCount,
		}
	}

	if m.ActiveEnvEnvironments != nil {
		envs := model.ToTypedSlice[api.ActiveEnvironmentsInputEnvironments](m.ActiveEnvEnvironments)
		data.ActiveEnvironments = &api.ActiveEnvironmentsInput{Environments: &envs}
	}

	if m.VMwareSubLevel != nil {
		levels := model.ToTypedSlice[api.VMwareSubscriptionInputLevel](m.VMwareSubLevel)
		data.VmwareSubscription = &api.VMwareSubscriptionInput{Level: &levels}
	}

	if m.VsphereVmEncryptionEnabled != nil || m.VsphereVmEncryptionPolicy != nil ||
		m.VsphereSrmEnabled != nil || m.VsphereNiocEnabled != nil || m.VsphereNiocDetails != nil ||
		m.VspherePortMirroringEnabled != nil || m.VspherePortMirroringDetails != nil {
		data.VsphereCore = &api.VsphereCoreInput{
			VmEncryptionEnabled:  m.VsphereVmEncryptionEnabled,
			VmEncryptionPolicy:   m.VsphereVmEncryptionPolicy,
			SrmEnabled:           m.VsphereSrmEnabled,
			NiocEnabled:          m.VsphereNiocEnabled,
			NiocDetails:          m.VsphereNiocDetails,
			PortMirroringEnabled: m.VspherePortMirroringEnabled,
			PortMirroringDetails: m.VspherePortMirroringDetails,
		}
	}

	if m.NsxFeatures != nil {
		features := model.ToTypedSlice[api.NsxInputFeatures](m.NsxFeatures)
		data.Nsx = &api.NsxInput{Features: &features}
	}

	if m.AriaOpsFeatures != nil {
		features := model.ToTypedSlice[api.AriaOpsInputFeatures](m.AriaOpsFeatures)
		data.AriaOps = &api.AriaOpsInput{Features: &features}
	}

	if m.AriaAutomationFeatures != nil {
		features := model.ToTypedSlice[api.AriaAutomationInputFeatures](m.AriaAutomationFeatures)
		data.AriaAutomation = &api.AriaAutomationInput{Features: &features}
	}

	if m.AriaSecureFeatures != nil {
		features := model.ToTypedSlice[api.AriaSecureInputFeatures](m.AriaSecureFeatures)
		data.AriaSecure = &api.AriaSecureInput{Features: &features}
	}

	if m.CustomerPhysicalLocationsCount != nil || m.CustomerTargetHardware != nil {
		data.CustomerDetails = &api.CustomerDetailsInput{
			PhysicalLocationsCount: m.CustomerPhysicalLocationsCount,
			TargetHardware:         m.CustomerTargetHardware,
		}
	}

	return data
}

func estimationDetailToAPI(est estimation.Estimation) api.EstimationDetail {
	detail := api.EstimationDetail{Reason: est.Reason}
	if est.IsRanged() {
		min := est.MinDuration.String()
		max := est.MaxDuration.String()
		detail.MinDuration = &min
		detail.MaxDuration = &max
	} else {
		d := est.Duration.String()
		detail.Duration = &d
	}
	return detail
}
