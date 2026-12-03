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
