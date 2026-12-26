package ir

import "github.com/aiulian25/composewright/internal/secrets"

const (
	Version = "1"

	RoleApp    = "app"
	RoleDB     = "db"
	RoleCache  = "cache"
	RoleWorker = "worker"
	RoleProxy  = "proxy"
	RoleInit   = "init"

	ProtocolTCP = "tcp"
	ProtocolUDP = "udp"

	ConditionStarted   = "service_started"
	ConditionHealthy   = "service_healthy"
	ConditionCompleted = "service_completed_successfully"

	NeedHostNetwork  = "host_network"
	NeedDevices      = "devices"
	NeedPrivileged   = "privileged"
	NeedBindMount    = "bind_mount"
	NeedLowPort      = "low_port"
	NeedCapAdd       = "cap_add"
	NeedDockerSocket = "docker_socket"

	// DockerSocket is where a granted docker_socket comes from on the host.
	DockerSocket     = "/var/run/docker.sock"
	dockerSocketName = "docker.sock"
	optionalEnvField = "optional_env"
	// optionalServicesField and configFilesField are filled from the
	// repository, never by a model.
	optionalServicesField = "optional_services"
	configFilesField      = "config_files"
	// ConfigDirectory is the folder beside compose.yaml that holds the
	// files bundled for the services; ConfigFileMode is their mode, so
	// the container reads them whatever user it runs as.
	ConfigDirectory  = "config"
	ConfigFileMode   = 0o644
	profileSeparator = ", "

	GeneratePassword24 = secrets.GeneratePassword24
	GenerateHex32      = secrets.GenerateHex32
	GenerateBase64     = secrets.GenerateBase64
	GenerateUUID       = secrets.GenerateUUID
	GenerateLaravelKey = secrets.GenerateLaravelKey

	ConfidenceHigh   = "high"
	ConfidenceMedium = "medium"
	ConfidenceLow    = "low"

	SourceCompose      = "compose"
	SourceEnvSample    = "env_sample"
	SourceDockerfile   = "dockerfile"
	SourceOCILabel     = "oci_label"
	SourceSidecarRule  = "sidecar_rule"
	SourceHealthchecks = "healthcheck_catalogue"
	SourceReadme       = "readme"
	SourceCode         = "code"
	SourceHelm         = "helm"
	SourceCIWorkflow   = "ci_workflow"
	SourceCatalogue    = "catalogue"
	SourceModel        = "model"
	SourceUser         = "user"
	SourceDefault      = "default"

	HealthcheckCommand = "CMD"
	HealthcheckShell   = "CMD-SHELL"
)

var (
	Roles        = []string{RoleApp, RoleDB, RoleCache, RoleWorker, RoleProxy, RoleInit}
	Protocols    = []string{ProtocolTCP, ProtocolUDP}
	Conditions   = []string{ConditionStarted, ConditionHealthy, ConditionCompleted}
	Capabilities = []string{NeedHostNetwork, NeedDevices, NeedPrivileged, NeedBindMount, NeedLowPort, NeedCapAdd, NeedDockerSocket}
	Generators   = []string{"", GeneratePassword24, GenerateHex32, GenerateBase64, GenerateUUID, GenerateLaravelKey}
	Confidences  = []string{ConfidenceHigh, ConfidenceMedium, ConfidenceLow}
	Sources      = []string{
		SourceCompose, SourceEnvSample, SourceDockerfile, SourceOCILabel, SourceSidecarRule, SourceHealthchecks, SourceReadme,
		SourceCode, SourceHelm, SourceCIWorkflow, SourceCatalogue, SourceModel, SourceUser, SourceDefault,
	}
)

// The places one mount's data can live; a mount that names none follows
// the project's storage style.
const (
	MountNamed    = "named"
	MountFolder   = "folder"
	MountHostPath = "host_path"
)

// MountStorages are the values Volume.Storage takes besides empty.
var MountStorages = []string{MountNamed, MountFolder, MountHostPath}
