package tools

// Pinned downloads. To upgrade: bump the version, download each file from the
// official URL and replace its SHA-256 (sha256sum). The Go toolchain is not
// pinned here: its checksums come from go.dev's release manifest.

const (
	awsVersion    = "2.44.1"
	gcloudVersion = "596.0.0"
	azVersion     = "2.94.1"
	uvVersion     = "0.13.15"
	pythonVersion = "3.12" // for gcloud on macOS and az on Linux/macOS, provided by uv
)

type pin struct{ url, sha256 string }

// key is GOOS/GOARCH.
var awsPins = map[string]pin{
	"linux/amd64":   {"https://awscli.amazonaws.com/awscli-exe-linux-x86_64-" + awsVersion + ".zip", "d0117b7eb21882a67ff52e43dcf0a3c8f15153a1142a8b9756219501ec9be702"},
	"linux/arm64":   {"https://awscli.amazonaws.com/awscli-exe-linux-aarch64-" + awsVersion + ".zip", "a2ab353d6ce5db0eb89d5d79f01da5858f049074d9a8a79ebf0c6e070832c20c"},
	"darwin/amd64":  {"https://awscli.amazonaws.com/AWSCLIV2-" + awsVersion + ".pkg", "287532ac12e8632a5b11d10526bf694d77fc818fccc5173660d93a88c5545f46"},
	"darwin/arm64":  {"https://awscli.amazonaws.com/AWSCLIV2-" + awsVersion + ".pkg", "287532ac12e8632a5b11d10526bf694d77fc818fccc5173660d93a88c5545f46"},
	"windows/amd64": {"https://awscli.amazonaws.com/AWSCLIV2-" + awsVersion + ".msi", "3bd5676cb9c506c895c8b6f64de3d29dae792af17927aff0bedfb2cdc9cf5875"},
	"windows/arm64": {"https://awscli.amazonaws.com/AWSCLIV2-" + awsVersion + ".msi", "3bd5676cb9c506c895c8b6f64de3d29dae792af17927aff0bedfb2cdc9cf5875"}, // x64, runs emulated
}

const gcloudBase = "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-" + gcloudVersion

var gcloudPins = map[string]pin{
	"linux/amd64":   {gcloudBase + "-linux-x86_64.tar.gz", "766c7843bb19bbdad8699531532af6a7d30b7b39709a245529f92b3410fc4ea8"},
	"linux/arm64":   {gcloudBase + "-linux-arm.tar.gz", "63ab26852e061b17ec864021e38ef86afc4ef0fe242fb98c786cee409851e353"},
	"darwin/amd64":  {gcloudBase + "-darwin-x86_64.tar.gz", "4f06933431387260a2b39ed879d1ac19336226eba5b9b18735cc832daf1cdf03"},
	"darwin/arm64":  {gcloudBase + "-darwin-arm.tar.gz", "0cc416deea1cc44c5a2353d0af1e43a3d545300c49bfd39da9716f3e0a69242f"},
	"windows/amd64": {gcloudBase + "-windows-x86_64.zip", "d3ec9c13944f990fc63069251175f5a431141152255ba3deac224dc1d9019bc7"},
	"windows/arm64": {gcloudBase + "-windows-x86_64.zip", "d3ec9c13944f990fc63069251175f5a431141152255ba3deac224dc1d9019bc7"}, // x64, runs emulated
}

// Windows has an official self-contained zip (Python included). Linux and
// macOS have none, so az is pip-installed into a private uv environment.
var azWindowsPin = pin{"https://azcliprod.blob.core.windows.net/zip/azure-cli-" + azVersion + "-x64.zip", "105baec398c3d4026aefca78642d9023d2cd9973c1735986f729131742bddf62"}

const uvBase = "https://github.com/astral-sh/uv/releases/download/" + uvVersion + "/uv-"

var uvPins = map[string]pin{
	"linux/amd64":   {uvBase + "x86_64-unknown-linux-musl.tar.gz", "9312d81a64fc84137f4dadcd7159dbe5d646abb5d1d409a7f3c5a3ba2f6eed3b"},
	"linux/arm64":   {uvBase + "aarch64-unknown-linux-musl.tar.gz", "eab6756903bfbaf27015064efa62cf673666824af90cae099f5ba309005fd133"},
	"darwin/amd64":  {uvBase + "x86_64-apple-darwin.tar.gz", "75e3ab5a3697d6dcc63c1a164d22e1737b7f3d14f81ee0a139eae6727f95def5"},
	"darwin/arm64":  {uvBase + "aarch64-apple-darwin.tar.gz", "fd5de59c5e2bb987ee79ecfc4176973a0ad0befa8a8833e2dbf09a17678a6c21"},
	"windows/amd64": {uvBase + "x86_64-pc-windows-msvc.zip", "acd56d3aa1f34368c52f7f5d3230abdf3e17f43247c396c0096821f5219b5c6c"},
	"windows/arm64": {uvBase + "aarch64-pc-windows-msvc.zip", "3992b7145b046670430ef0b7797c6df30072f934c944cc3cd0ef67630eef2055"},
}
