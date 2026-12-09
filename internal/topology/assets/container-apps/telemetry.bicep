// Azure Monitor native OTLP ingestion for the Container Apps profile.
// Go workloads export vendor-neutral OTLP/HTTP to an internal OpenTelemetry
// Collector. The Collector authenticates to the Data Collection Rule with its
// own managed identity; no ingestion key or connection string is issued.
param location string
@minLength(2)
@maxLength(19)
param namePrefix string
param environmentName string
param containerRegistryName string
param logAnalyticsWorkspaceId string
@description('Collector Container App name; workloads reach it at http://<name> inside the environment.')
param collectorName string
@description('Reviewed OpenTelemetry Collector contrib image (0.148.0+ with azure_auth and cumulativetodelta), pinned by digest in the selected ACR.')
param collectorImage string
@description('PostgreSQL flexible server monitored by saturation alerts.')
param postgresServerName string
@description('Existing action group resource ID notified by alerts; empty creates alerts without notifications.')
param actionGroupId string = ''
@description('HTTPS health URL probed by a standard availability test; empty disables the test.')
param availabilityTestUrl string = ''
@description('Alert when the active canonical publication is older than this many seconds. Ingestion is operator-triggered; the default allows a daily cadence plus slack.')
@minValue(600)
param maxDataAgeSeconds int = 93600

// The metrics stream must match the DCR declaration and metrics URL exactly.
var metricsStream = 'Custom-Metrics-Otel'
var appInsightsReference = 'applicationInsights'

resource environment 'Microsoft.App/managedEnvironments@2024-03-01' existing = {
  name: environmentName
}
resource registry 'Microsoft.ContainerRegistry/registries@2023-07-01' existing = {
  name: containerRegistryName
}

resource insights 'Microsoft.Insights/components@2020-02-02' = {
  name: '${namePrefix}-insights'
  location: location
  kind: 'other'
  properties: {
    Application_Type: 'other'
    WorkspaceResourceId: logAnalyticsWorkspaceId
    IngestionMode: 'LogAnalytics'
    DisableLocalAuth: true
  }
}

resource metricsWorkspace 'Microsoft.Monitor/accounts@2023-04-03' = {
  name: '${namePrefix}-metrics'
  location: location
}

resource endpoint 'Microsoft.Insights/dataCollectionEndpoints@2024-03-11' = {
  name: '${namePrefix}-otlp-dce'
  location: location
  properties: {
    networkAcls: { publicNetworkAccess: 'Enabled' }
  }
}

resource rule 'Microsoft.Insights/dataCollectionRules@2024-03-11' = {
  name: '${namePrefix}-otlp-dcr'
  location: location
  properties: {
    description: 'CAO OTLP telemetry sent directly by the internal OpenTelemetry Collector.'
    dataCollectionEndpointId: endpoint.id
    references: {
      applicationInsights: [
        { resourceId: insights.id, name: appInsightsReference }
      ]
    }
    directDataSources: {
      otelMetrics: [
        {
          name: 'otelMetrics'
          streams: [metricsStream]
          enrichWithResourceAttributes: ['*']
          enrichWithReference: appInsightsReference
        }
      ]
      otelLogs: [
        {
          name: 'otelLogs'
          streams: ['Microsoft-OTel-Logs']
          enrichWithResourceAttributes: ['*']
          enrichWithReference: appInsightsReference
          replaceResourceIdWithReference: true
        }
      ]
      otelTraces: [
        {
          name: 'otelTraces'
          streams: ['Microsoft-OTel-Traces-Spans', 'Microsoft-OTel-Traces-Events', 'Microsoft-OTel-Traces-Resources']
          enrichWithResourceAttributes: ['*']
          enrichWithReference: appInsightsReference
          replaceResourceIdWithReference: true
        }
      ]
    }
    destinations: {
      monitoringAccounts: [
        { accountResourceId: metricsWorkspace.id, name: 'metrics' }
      ]
      logAnalytics: [
        { workspaceResourceId: logAnalyticsWorkspaceId, name: 'logs' }
      ]
    }
    dataFlows: [
      { streams: [metricsStream], destinations: ['metrics'] }
      {
        streams: ['Microsoft-OTel-Logs', 'Microsoft-OTel-Traces-Spans', 'Microsoft-OTel-Traces-Events', 'Microsoft-OTel-Traces-Resources']
        destinations: ['logs']
      }
    ]
  }
}

resource identity 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: '${namePrefix}-otelcol-identity'
  location: location
}

resource acrPull 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(registry.id, identity.id, 'AcrPull')
  scope: registry
  properties: {
    roleDefinitionId: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '7f951dda-4ed3-4680-a7ca-43fe172d538d')
    principalId: identity.properties.principalId
    principalType: 'ServicePrincipal'
  }
}

// Monitoring Metrics Publisher on this DCR only; it grants no read access.
resource publisher 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(rule.id, identity.id, 'Monitoring Metrics Publisher')
  scope: rule
  properties: {
    roleDefinitionId: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', '3913510d-42f4-4e42-8a64-420c390055eb')
    principalId: identity.properties.principalId
    principalType: 'ServicePrincipal'
  }
}

var ingestionPrefix = 'datacollectionRules/${rule.properties.immutableId}/streams'
var collectorConfig = {
  extensions: {
    health_check: { endpoint: '0.0.0.0:13133' }
    azure_auth: {
      managed_identity: { client_id: identity.properties.clientId }
      scopes: ['https://monitor.azure.com/.default']
    }
  }
  receivers: {
    otlp: { protocols: { http: { endpoint: '0.0.0.0:4318' } } }
  }
  processors: {
    memory_limiter: { check_interval: '1s', limit_percentage: 80, spike_limit_percentage: 20 }
    // Application Insights metric experiences require delta temporality.
    cumulativetodelta: {}
    batch: {}
  }
  exporters: {
    'otlphttp/azuremonitor': {
      traces_endpoint: '${endpoint.properties.logsIngestion.endpoint}/${ingestionPrefix}/Microsoft-OTLP-Traces/otlp/v1/traces'
      logs_endpoint: '${endpoint.properties.logsIngestion.endpoint}/${ingestionPrefix}/Microsoft-OTLP-Logs/otlp/v1/logs'
      metrics_endpoint: '${endpoint.properties.metricsIngestion.endpoint}/${ingestionPrefix}/${metricsStream}/otlp/v1/metrics'
      auth: { authenticator: 'azure_auth' }
      // Bounded in-memory buffering rides out short ingestion outages; data
      // still in the queue is lost on restart and counted as send failures.
      sending_queue: { enabled: true, num_consumers: 4, queue_size: 1000 }
      retry_on_failure: { enabled: true, initial_interval: '5s', max_interval: '30s', max_elapsed_time: '300s' }
    }
  }
  service: {
    extensions: ['health_check', 'azure_auth']
    // Self-monitoring: the Collector's own exporter and queue metrics enter
    // its metrics pipeline through the local receiver and reach the Azure
    // Monitor workspace beside workload metrics. Total export failure also
    // stops these, which the absence rule detects.
    telemetry: {
      logs: { level: 'info' }
      metrics: {
        level: 'normal'
        readers: [
          {
            periodic: {
              interval: 60000
              exporter: { otlp: { protocol: 'http/protobuf', endpoint: 'http://localhost:4318/v1/metrics' } }
            }
          }
        ]
      }
    }
    pipelines: {
      traces: { receivers: ['otlp'], processors: ['memory_limiter', 'batch'], exporters: ['otlphttp/azuremonitor'] }
      metrics: { receivers: ['otlp'], processors: ['memory_limiter', 'cumulativetodelta', 'batch'], exporters: ['otlphttp/azuremonitor'] }
      logs: { receivers: ['otlp'], processors: ['memory_limiter', 'batch'], exporters: ['otlphttp/azuremonitor'] }
    }
  }
}

resource collector 'Microsoft.App/containerApps@2024-03-01' = {
  name: collectorName
  location: location
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: { '${identity.id}': {} }
  }
  properties: {
    managedEnvironmentId: environment.id
    workloadProfileName: 'Consumption'
    configuration: {
      activeRevisionsMode: 'Single'
      // Environment-internal only. Plain HTTP stays inside the environment so
      // OTLP POSTs are not redirected; nothing outside the environment can reach it.
      ingress: {
        external: false
        targetPort: 4318
        transport: 'http'
        allowInsecure: true
      }
      registries: [
        { server: registry.properties.loginServer, identity: identity.id }
      ]
    }
    template: {
      scale: { minReplicas: 1, maxReplicas: 1 }
      containers: [
        {
          name: 'otelcol'
          image: collectorImage
          args: ['--config=env:CAO_OTELCOL_CONFIG']
          env: [
            // JSON is valid YAML for the Collector's env config provider.
            { name: 'CAO_OTELCOL_CONFIG', value: string(collectorConfig) }
          ]
          resources: { cpu: json('0.5'), memory: '1Gi' }
          probes: [
            { type: 'Startup', httpGet: { path: '/', port: 13133 }, periodSeconds: 5, failureThreshold: 60 }
            { type: 'Liveness', httpGet: { path: '/', port: 13133 }, periodSeconds: 30 }
            { type: 'Readiness', httpGet: { path: '/', port: 13133 }, periodSeconds: 10 }
          ]
        }
      ]
    }
  }
  dependsOn: [acrPull, publisher]
}

output otlpEndpoint string = 'http://${collector.name}'
output applicationInsightsName string = insights.name
output dataCollectionRuleId string = rule.id
output azureMonitorWorkspaceId string = metricsWorkspace.id
output sloRuleGroupId string = sloRules.id

// Alerts. Request, ingestion and Collector health alert on unsampled metrics in
// the Azure Monitor workspace; trace sampling does not reduce them. Log alerts
// remain only for diagnostics that metrics do not carry. Queries select only
// counts and bounded names; notifications never include URLs, log bodies or
// attributes. Runbook: docs/telemetry-azure-monitor.md#runbook.
var runbookUrl = 'https://github.com/githubnext/gh-cao/blob/main/docs/telemetry-azure-monitor.md#runbook'
var logAlertActions = empty(actionGroupId) ? {} : { actionGroups: [actionGroupId] }
var metricAlertActions = empty(actionGroupId) ? [] : [{ actionGroupId: actionGroupId }]
var prometheusActions = empty(actionGroupId) ? [] : [{ actionGroupId: actionGroupId }]

var logAlerts = [
  {
    name: 'failed-dependencies'
    description: 'CAO calls to PostgreSQL, GitHub or other dependencies are failing (sampled traces). Runbook: ${runbookUrl}'
    severity: 3
    scope: insights.id
    query: 'dependencies | where success == false and name != \'cao_dashboard.ingest.run\' and resultCode !in (\'404\', \'410\')'
    threshold: 10
    window: 'PT15M'
  }
]

resource logAlertRules 'Microsoft.Insights/scheduledQueryRules@2023-03-15-preview' = [for alert in logAlerts: {
  name: '${namePrefix}-${alert.name}'
  location: location
  properties: {
    displayName: '${namePrefix} ${alert.name}'
    description: alert.description
    severity: alert.severity
    enabled: true
    scopes: [alert.scope]
    evaluationFrequency: 'PT5M'
    windowSize: alert.window
    autoMitigate: true
    criteria: {
      allOf: [
        {
          query: alert.query
          timeAggregation: 'Count'
          operator: 'GreaterThan'
          threshold: alert.threshold
          failingPeriods: { numberOfEvaluationPeriods: 1, minFailingPeriodsToAlert: 1 }
        }
      ]
    }
    actions: logAlertActions
  }
}]

resource postgres 'Microsoft.DBforPostgreSQL/flexibleServers@2024-08-01' existing = {
  name: postgresServerName
}

var metricAlerts = [
  { name: 'postgres-cpu', description: 'PostgreSQL CPU is saturated. Runbook: ${runbookUrl}#postgres-cpu', scope: postgres.id, metric: 'cpu_percent', threshold: 80 }
  { name: 'postgres-storage', description: 'PostgreSQL storage is nearly full. Runbook: ${runbookUrl}#postgres-storage', scope: postgres.id, metric: 'storage_percent', threshold: 85 }
  { name: 'collector-restarts', description: 'The OpenTelemetry Collector is restarting. Runbook: ${runbookUrl}#collector-restarts', scope: collector.id, metric: 'RestartCount', threshold: 0 }
]

resource metricAlertRules 'Microsoft.Insights/metricAlerts@2018-03-01' = [for alert in metricAlerts: {
  name: '${namePrefix}-${alert.name}'
  location: 'global'
  properties: {
    description: alert.description
    severity: 2
    enabled: true
    scopes: [alert.scope]
    evaluationFrequency: 'PT5M'
    windowSize: 'PT15M'
    autoMitigate: true
    criteria: {
      'odata.type': 'Microsoft.Azure.Monitor.SingleResourceMultipleMetricCriteria'
      allOf: [
        {
          criterionType: 'StaticThresholdCriterion'
          name: alert.metric
          metricName: alert.metric
          operator: 'GreaterThan'
          threshold: alert.threshold
          timeAggregation: alert.metric == 'RestartCount' ? 'Total' : 'Average'
        }
      ]
    }
    actions: metricAlertActions
  }
}]

// SLO and platform-health rules evaluated by Azure Monitor managed Prometheus
// against the workspace that receives unsampled OTLP metrics. The Collector
// converts metrics to delta temporality, so counters and histograms aggregate
// with sum_over_time rather than rate() or increase().
var sloAlerts = [
  {
    alert: 'cao-operational-store-unavailable'
    severity: 1
    for: 'PT5M'
    expression: 'max({"cao_dashboard.health.operational.up"}) < 1'
    description: 'The CAO dashboard cannot reach its operational store.'
  }
  {
    alert: 'cao-data-unavailable'
    severity: 2
    for: 'PT15M'
    expression: 'max({"cao_dashboard.health.data.available"}) < 1'
    description: 'The CAO dashboard has no readable canonical publication.'
  }
  {
    alert: 'cao-data-stale'
    severity: 3
    for: 'PT15M'
    expression: 'min({"cao_dashboard.data.age"}) > ${maxDataAgeSeconds}'
    description: 'The active CAO canonical publication is older than ${maxDataAgeSeconds} seconds.'
  }
  {
    alert: 'cao-dashboard-telemetry-absent'
    severity: 2
    for: 'PT5M'
    expression: 'absent_over_time({"cao_dashboard.health.operational.up"}[15m])'
    description: 'No CAO dashboard health metrics arrived for 15 minutes: the dashboard or the telemetry path is down.'
  }
  {
    alert: 'cao-server-errors'
    severity: 2
    for: 'PT10M'
    expression: 'sum(histogram_count(sum_over_time({"http.server.request.duration", "http.response.status_code"=~"5.."}[5m]))) / sum(histogram_count(sum_over_time({"http.server.request.duration"}[5m]))) > 0.05'
    description: 'More than 5% of CAO dashboard requests returned 5xx.'
  }
  {
    alert: 'cao-server-latency'
    severity: 3
    for: 'PT15M'
    expression: 'histogram_quantile(0.95, sum(sum_over_time({"http.server.request.duration"}[10m]))) > 2'
    description: 'CAO dashboard p95 request latency is above 2 seconds.'
  }
  {
    alert: 'cao-ingestion-failed'
    severity: 2
    for: 'PT1M'
    expression: 'sum(sum_over_time({"cao_dashboard.ingest.run.count", "cao_dashboard.ingest.outcome"="failure"}[1h])) > 0'
    description: 'A CAO snapshot ingestion run failed in the last hour.'
  }
  {
    alert: 'cao-collector-export-failures'
    severity: 2
    for: 'PT1M'
    // Managed Prometheus rejects metric-name regexes; failure series appear only after a failure.
    expression: '(sum(sum_over_time({"otelcol_exporter_send_failed_spans"}[15m])) or vector(0)) + (sum(sum_over_time({"otelcol_exporter_send_failed_metric_points"}[15m])) or vector(0)) + (sum(sum_over_time({"otelcol_exporter_send_failed_log_records"}[15m])) or vector(0)) > 0'
    description: 'The OpenTelemetry Collector failed to export telemetry to Azure Monitor; data was dropped.'
  }
  {
    alert: 'cao-collector-queue-saturated'
    severity: 3
    for: 'PT10M'
    expression: 'max({"otelcol_exporter_queue_size"}) / max({"otelcol_exporter_queue_capacity"}) > 0.8'
    description: 'The OpenTelemetry Collector export queue is above 80% of capacity.'
  }
]

resource sloRules 'Microsoft.AlertsManagement/prometheusRuleGroups@2023-03-01' = {
  name: '${namePrefix}-cao-slo'
  location: location
  properties: {
    description: 'CAO platform SLO and telemetry-health alerts. Runbook: ${runbookUrl}'
    scopes: [metricsWorkspace.id]
    enabled: true
    interval: 'PT1M'
    rules: [for item in sloAlerts: {
      alert: item.alert
      enabled: true
      expression: item.expression
      for: item.for
      severity: item.severity
      annotations: { description: '${item.description} Runbook: ${runbookUrl}#${item.alert}' }
      resolveConfiguration: { autoResolved: true, timeToResolve: 'PT10M' }
      actions: prometheusActions
    }]
  }
}

var availabilityEnabled = !empty(availabilityTestUrl)
var availabilityName = '${namePrefix}-health'
resource availability 'Microsoft.Insights/webtests@2022-06-15' = if (availabilityEnabled) {
  name: availabilityName
  location: location
  tags: { 'hidden-link:${insights.id}': 'Resource' }
  kind: 'standard'
  properties: {
    SyntheticMonitorId: availabilityName
    Name: availabilityName
    Description: 'CAO dashboard /api/health'
    Enabled: true
    Frequency: 300
    Timeout: 30
    Kind: 'standard'
    RetryEnabled: true
    Locations: [
      { Id: 'us-va-ash-azr' }
      { Id: 'us-tx-sn1-azr' }
      { Id: 'us-il-ch1-azr' }
      { Id: 'emea-nl-ams-azr' }
      { Id: 'apac-sg-sin-azr' }
    ]
    Request: { RequestUrl: availabilityTestUrl, HttpVerb: 'GET', ParseDependentRequests: false }
    ValidationRules: { ExpectedHttpStatusCode: 200, SSLCheck: true, SSLCertRemainingLifetimeCheck: 7 }
  }
}

resource availabilityAlert 'Microsoft.Insights/metricAlerts@2018-03-01' = if (availabilityEnabled) {
  name: '${namePrefix}-availability'
  location: 'global'
  tags: { 'hidden-link:${insights.id}': 'Resource', 'hidden-link:${availability.id}': 'Resource' }
  properties: {
    description: 'The CAO dashboard health endpoint is failing from multiple locations. Runbook: ${runbookUrl}#availability'
    severity: 1
    enabled: true
    scopes: [availability.id, insights.id]
    evaluationFrequency: 'PT1M'
    windowSize: 'PT5M'
    criteria: {
      'odata.type': 'Microsoft.Azure.Monitor.WebtestLocationAvailabilityCriteria'
      webTestId: availability.id
      componentId: insights.id
      failedLocationCount: 2
    }
    actions: metricAlertActions
  }
}
