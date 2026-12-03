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
    }
  }
  service: {
    extensions: ['health_check', 'azure_auth']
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
output workbookId string = workbook.id

// Operational alerts. Queries select only counts and bounded names; they never
// project request URLs, log bodies or attributes into notifications.
var logAlertActions = empty(actionGroupId) ? {} : { actionGroups: [actionGroupId] }
var metricAlertActions = empty(actionGroupId) ? [] : [{ actionGroupId: actionGroupId }]

var logAlerts = [
  {
    name: 'failed-requests'
    description: 'CAO server requests are failing.'
    severity: 2
    scope: insights.id
    query: 'requests | where success == false'
    threshold: 5
    window: 'PT5M'
  }
  {
    name: 'failed-dependencies'
    description: 'CAO calls to PostgreSQL, GitHub or other dependencies are failing.'
    severity: 3
    scope: insights.id
    query: 'dependencies | where success == false and name != \'cao_dashboard.ingest.run\' and resultCode !in (\'404\', \'410\')'
    threshold: 10
    window: 'PT15M'
  }
  {
    name: 'ingestion-failed'
    description: 'A CAO snapshot ingestion run failed.'
    severity: 2
    scope: insights.id
    query: 'union requests, dependencies | where name == \'cao_dashboard.ingest.run\' and success == false'
    threshold: 0
    window: 'PT1H'
  }
  {
    name: 'collector-export-errors'
    description: 'The OpenTelemetry Collector cannot export to Azure Monitor; telemetry is being dropped.'
    severity: 2
    scope: logAnalyticsWorkspaceId
    query: 'ContainerAppConsoleLogs | where ContainerAppName == \'${collectorName}\' | where Log has_any (\'Exporting failed\', \'Permanent error\', \'Dropping data\')'
    threshold: 0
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
  { name: 'postgres-cpu', description: 'PostgreSQL CPU is saturated.', scope: postgres.id, metric: 'cpu_percent', threshold: 80 }
  { name: 'postgres-storage', description: 'PostgreSQL storage is nearly full.', scope: postgres.id, metric: 'storage_percent', threshold: 85 }
  { name: 'collector-restarts', description: 'The OpenTelemetry Collector is restarting.', scope: collector.id, metric: 'RestartCount', threshold: 0 }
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

var workbookQuery = [
  {
    title: 'Requests and failures by service'
    query: 'requests | summarize requests = count(), failures = countif(success == false and resultCode !in (\'404\', \'410\')), p95_ms = percentile(duration, 95) by cloud_RoleName, bin(timestamp, 5m) | order by timestamp asc'
    visualization: 'timechart'
  }
  {
    title: 'Slowest operations'
    query: 'requests | summarize count(), p50_ms = percentile(duration, 50), p95_ms = percentile(duration, 95) by cloud_RoleName, name | top 20 by p95_ms desc'
    visualization: 'table'
  }
  {
    title: 'Dependencies by target'
    query: 'dependencies | summarize calls = count(), failures = countif(success == false and resultCode !in (\'404\', \'410\')), p95_ms = percentile(duration, 95) by cloud_RoleName, type, target, name | top 25 by calls desc'
    visualization: 'table'
  }
  {
    title: 'Exceptions by type'
    query: 'exceptions | summarize count() by cloud_RoleName, type, outerMessage | top 25 by count_ desc'
    visualization: 'table'
  }
  {
    title: 'Replicas'
    query: 'union requests, dependencies | summarize items = count() by cloud_RoleName, cloud_RoleInstance, bin(timestamp, 15m) | order by timestamp asc'
    visualization: 'timechart'
  }
]

var workbookItems = [for (item, i) in workbookQuery: {
  type: 3
  name: 'query-${i}'
  content: {
    version: 'KqlItem/1.0'
    title: item.title
    query: item.query
    size: 0
    timeContext: { durationMs: 86400000 }
    queryType: 0
    resourceType: 'microsoft.insights/components'
    visualization: item.visualization
  }
}]

resource workbook 'Microsoft.Insights/workbooks@2023-06-01' = {
  name: guid(insights.id, 'cao-operations-workbook')
  location: location
  kind: 'shared'
  properties: {
    displayName: '${namePrefix} CAO operations'
    category: 'workbook'
    sourceId: insights.id
    serializedData: string({
      version: 'Notebook/1.0'
      items: workbookItems
      isLocked: false
      fallbackResourceIds: [insights.id]
    })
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
    description: 'The CAO dashboard health endpoint is failing from multiple locations.'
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
