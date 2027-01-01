package container

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	sdkClient "github.com/moby/moby/client"
	"github.com/moby/moby/client/pkg/versions"
	log "github.com/sirupsen/logrus"
	"golang.org/x/net/context"

	"github.com/beatkind/watchtower/v2/pkg/registry"
	"github.com/beatkind/watchtower/v2/pkg/registry/digest"
	t "github.com/beatkind/watchtower/v2/pkg/types"
)

const defaultStopSignal = "SIGTERM"

// A Client is the interface through which watchtower interacts with the
// Docker API.
type Client interface {
	ListContainers(t.Filter) ([]t.Container, error)
	GetContainer(containerID t.ContainerID) (t.Container, error)
	StopContainer(t.Container, time.Duration) error
	StartContainer(t.Container) (t.ContainerID, error)
	RenameContainer(t.Container, string) error
	IsContainerStale(t.Container, t.UpdateParams) (stale bool, latestImage t.ImageID, err error)
	ExecuteCommand(containerID t.ContainerID, command string, timeout int) (SkipUpdate bool, err error)
	RemoveImageByID(t.ImageID) error
	WarnOnHeadPullFailed(container t.Container) bool
}

// NewClient returns a new Client instance which can be used to interact with
// the Docker API.
// The client reads its configuration from the following environment variables:
//   - DOCKER_HOST			the docker-engine host to send api requests to
//   - DOCKER_TLS_VERIFY		whether to verify tls certificates
//   - DOCKER_API_VERSION	the minimum docker api version to work with
func NewClient(opts ClientOptions) Client {
	cli, err := sdkClient.New(sdkClient.FromEnv)

	if err != nil {
		log.Fatalf("Error instantiating Docker client: %s", err)
	}

	return dockerClient{
		api:           cli,
		ClientOptions: opts,
	}
}

// ClientOptions contains the options for how the docker client wrapper should behave
type ClientOptions struct {
	RemoveVolumes           bool
	IncludeStopped          bool
	ReviveStopped           bool
	IncludeRestarting       bool
	DisableMemorySwappiness bool
	WarnOnHeadFailed        WarningStrategy
}

// WarningStrategy is a value determining when to show warnings
type WarningStrategy string

const (
	// WarnAlways warns whenever the problem occurs
	WarnAlways WarningStrategy = "always"
	// WarnNever never warns when the problem occurs
	WarnNever WarningStrategy = "never"
	// WarnAuto skips warning when the problem was expected
	WarnAuto WarningStrategy = "auto"
)

type dockerClient struct {
	api sdkClient.APIClient
	ClientOptions
}

func (client dockerClient) WarnOnHeadPullFailed(container t.Container) bool {
	if client.WarnOnHeadFailed == WarnAlways {
		return true
	}
	if client.WarnOnHeadFailed == WarnNever {
		return false
	}

	return registry.WarnOnAPIConsumption(container)
}

func (client dockerClient) ListContainers(fn t.Filter) ([]t.Container, error) {
	cs := []t.Container{}
	bg := context.Background()

	if client.IncludeStopped && client.IncludeRestarting {
		log.Debug("Retrieving running, stopped, restarting and exited containers")
	} else if client.IncludeStopped {
		log.Debug("Retrieving running, stopped and exited containers")
	} else if client.IncludeRestarting {
		log.Debug("Retrieving running and restarting containers")
	} else {
		log.Debug("Retrieving running containers")
	}

	filter := client.createListFilter()
	containers, err := client.api.ContainerList(
		bg,
		sdkClient.ContainerListOptions{
			Filters: filter,
		})

	if err != nil {
		return nil, err
	}

	for _, runningContainer := range containers.Items {

		c, err := client.GetContainer(t.ContainerID(runningContainer.ID))
		if err != nil {
			return nil, err
		}

		if fn(c) {
			cs = append(cs, c)
		}
	}

	return cs, nil
}

func (client dockerClient) createListFilter() sdkClient.Filters {
	filterArgs := make(sdkClient.Filters)
	filterArgs.Add("status", "running")

	if client.IncludeStopped {
		filterArgs.Add("status", "created")
		filterArgs.Add("status", "exited")
	}

	if client.IncludeRestarting {
		filterArgs.Add("status", "restarting")
	}

	return filterArgs
}

func (client dockerClient) GetContainer(containerID t.ContainerID) (t.Container, error) {
	bg := context.Background()

	inspected, err := client.api.ContainerInspect(bg, string(containerID), sdkClient.ContainerInspectOptions{})
	if err != nil {
		return &Container{}, err
	}
	containerInfo := inspected.Container
	configuredMac := configuredMacAddressFromRaw(inspected.Raw)

	netType, netContainerId, found := strings.Cut(string(containerInfo.HostConfig.NetworkMode), ":")
	if found && netType == "container" {
		parentContainer, err := client.api.ContainerInspect(bg, netContainerId, sdkClient.ContainerInspectOptions{})
		if err != nil {
			log.WithFields(map[string]interface{}{
				"container":         containerInfo.Name,
				"error":             err,
				"network-container": netContainerId,
			}).Warnf("Unable to resolve network container: %v", err)

		} else {
			// Replace the container ID with a container name to allow it to reference the re-created network container
			containerInfo.HostConfig.NetworkMode = container.NetworkMode(fmt.Sprintf("container:%s", parentContainer.Container.Name))
		}
	}

	imageInfo, err := client.api.ImageInspect(bg, containerInfo.Image)
	if err != nil {
		log.Warnf("Failed to retrieve container image info: %v", err)
		return &Container{containerInfo: &containerInfo, imageInfo: nil, configuredMac: configuredMac}, nil
	}

	return &Container{containerInfo: &containerInfo, imageInfo: &imageInfo.InspectResponse, configuredMac: configuredMac}, nil
}

func (client dockerClient) StopContainer(c t.Container, timeout time.Duration) error {
	bg := context.Background()
	signal := c.StopSignal()
	if signal == "" {
		signal = defaultStopSignal
	}

	idStr := string(c.ID())
	shortID := c.ID().ShortID()

	if c.IsRunning() {
		log.Infof("Stopping %s (%s) with %s", c.Name(), shortID, signal)
		if _, err := client.api.ContainerKill(bg, idStr, sdkClient.ContainerKillOptions{Signal: signal}); err != nil {
			return err
		}
	}

	// TODO: This should probably be checked.
	_ = client.waitForStopOrTimeout(c, timeout)

	if c.ContainerInfo().HostConfig.AutoRemove {
		log.Debugf("AutoRemove container %s, skipping ContainerRemove call.", shortID)
	} else {
		log.Debugf("Removing container %s", shortID)

		if _, err := client.api.ContainerRemove(bg, idStr, sdkClient.ContainerRemoveOptions{Force: true, RemoveVolumes: client.RemoveVolumes}); err != nil {
			if cerrdefs.IsNotFound(err) {
				log.Debugf("Container %s not found, skipping removal.", shortID)
				return nil
			}
			return err
		}
	}

	// Wait for container to be removed. In this case an error is a good thing
	if err := client.waitForStopOrTimeout(c, timeout); err == nil {
		return fmt.Errorf("container %s (%s) could not be removed", c.Name(), shortID)
	}

	return nil
}

func (client dockerClient) GetNetworkConfig(c t.Container) *network.NetworkingConfig {
	config := &network.NetworkingConfig{
		EndpointsConfig: make(map[string]*network.EndpointSettings, len(c.ContainerInfo().NetworkSettings.Networks)),
	}

	// Per-endpoint MAC addresses can only be set from API v1.44 on. On older daemons, the
	// MacAddress reported by inspect is runtime state rather than user configuration, and it
	// is not a valid option when creating a container.
	supportsEndpointMac := !versions.LessThan(client.api.ClientVersion(), "1.44")

	for name, original := range c.ContainerInfo().NetworkSettings.Networks {
		if original == nil {
			config.EndpointsConfig[name] = nil
			continue
		}
		// Copy the endpoint so the inspected container info is not mutated
		ep := original.Copy()
		config.EndpointsConfig[name] = ep

		// The MacAddress reported per endpoint is the address in use, which docker may have
		// generated. Only carry over an address the user configured, so a generated one is
		// not pinned (it would clash with the old container during a self-update).
		ep.MacAddress = nil
		if mac := configuredMacAddress(c, name); supportsEndpointMac {
			ep.MacAddress = mac
		} else if len(mac) > 0 {
			log.Warnf("Unable to keep the MAC address %s of %s, as that requires docker API version 1.44 or later", mac, c.Name())
		}

		aliases := make([]string, 0, len(ep.Aliases))
		cidAlias := c.ID().ShortID()

		// Remove the old container ID alias from the network aliases, as it would accumulate across updates otherwise
		for _, alias := range ep.Aliases {
			if alias == cidAlias {
				continue
			}
			aliases = append(aliases, alias)
		}

		ep.Aliases = aliases
	}
	return config
}

// mainNetworkName returns the name of the network the container's network mode attaches it
// to, or an empty string for modes without an endpoint of their own (host, none, container).
func mainNetworkName(hostConfig *container.HostConfig) string {
	if hostConfig == nil {
		return ""
	}
	switch mode := hostConfig.NetworkMode; {
	case mode.IsDefault():
		return network.NetworkBridge
	case mode.IsBridge(), mode.IsUserDefined():
		return mode.NetworkName()
	default:
		return ""
	}
}

// configuredMacAddress returns the MAC address the user configured for the given network
// of the container, or nil if there is none or it can not be determined.
//
// Inspect only reports the configured MAC address of the container's main network. For other
// networks, it does not tell a configured address apart from a generated one.
func configuredMacAddress(c t.Container, networkName string) network.HardwareAddr {
	if networkName == "" || networkName != mainNetworkName(c.ContainerInfo().HostConfig) {
		return nil
	}
	return c.ConfiguredMacAddress()
}

// configuredMacAddressFromRaw reads the MAC address the user configured for a container from
// its raw inspect response, or returns nil if there is none.
//
// The docker API reports it in the deprecated Config.MacAddress field (for API versions
// below 1.52), which is not part of the SDK types.
func configuredMacAddressFromRaw(raw []byte) network.HardwareAddr {
	var inspected struct {
		Config struct {
			MacAddress network.HardwareAddr
		}
	}
	if err := json.Unmarshal(raw, &inspected); err != nil {
		log.Warnf("Unable to read the configured MAC address: %v", err)
		return nil
	}
	return inspected.Config.MacAddress
}

func (client dockerClient) StartContainer(c t.Container) (t.ContainerID, error) {
	bg := context.Background()
	config := c.GetCreateConfig()
	hostConfig := c.GetCreateHostConfig()
	networkConfig := client.GetNetworkConfig(c)

	// this is a flag set for podman compatibility
	if client.DisableMemorySwappiness {
		hostConfig.MemorySwappiness = nil
	}

	// simpleNetworkConfig is a networkConfig with only 1 network.
	// see: https://github.com/docker/docker/issues/29265
	// The main network is preferred, as its MAC address is only kept when it is passed on create.
	simpleNetworkConfig := func() *network.NetworkingConfig {
		oneEndpoint := make(map[string]*network.EndpointSettings)
		if name := mainNetworkName(hostConfig); name != "" {
			if v, found := networkConfig.EndpointsConfig[name]; found {
				oneEndpoint[name] = v
				return &network.NetworkingConfig{EndpointsConfig: oneEndpoint}
			}
		}
		for k, v := range networkConfig.EndpointsConfig {
			oneEndpoint[k] = v
			// we only need 1
			break
		}
		return &network.NetworkingConfig{EndpointsConfig: oneEndpoint}
	}()

	name := c.Name()

	log.Infof("Creating %s", name)

	createdContainer, err := client.api.ContainerCreate(bg, sdkClient.ContainerCreateOptions{
		Config:           config,
		HostConfig:       hostConfig,
		NetworkingConfig: simpleNetworkConfig,
		Name:             name,
	})
	if err != nil {
		return "", err
	}

	createdContainerID := t.ContainerID(createdContainer.ID)

	if !(hostConfig.NetworkMode.IsHost()) {

		// The network passed on create is already connected. Disconnecting and connecting it
		// again would make the daemon drop the requested MAC address before the container
		// is started, so only the remaining networks are connected here.
		for k, v := range networkConfig.EndpointsConfig {
			if _, connected := simpleNetworkConfig.EndpointsConfig[k]; connected {
				continue
			}
			_, err = client.api.NetworkConnect(bg, k, sdkClient.NetworkConnectOptions{Container: createdContainer.ID, EndpointConfig: v})
			if err != nil {
				return createdContainerID, err
			}
		}

	}

	if !c.IsRunning() && !client.ReviveStopped {
		return createdContainerID, nil
	}

	return createdContainerID, client.doStartContainer(bg, c, createdContainerID)

}

func (client dockerClient) doStartContainer(bg context.Context, c t.Container, createdID t.ContainerID) error {
	name := c.Name()

	log.Debugf("Starting container %s (%s)", name, createdID.ShortID())
	_, err := client.api.ContainerStart(bg, string(createdID), sdkClient.ContainerStartOptions{})
	if err != nil {
		return err
	}
	return nil
}

func (client dockerClient) RenameContainer(c t.Container, newName string) error {
	bg := context.Background()
	log.Debugf("Renaming container %s (%s) to %s", c.Name(), c.ID().ShortID(), newName)
	_, err := client.api.ContainerRename(bg, string(c.ID()), sdkClient.ContainerRenameOptions{NewName: newName})
	return err
}

func (client dockerClient) IsContainerStale(container t.Container, params t.UpdateParams) (stale bool, latestImage t.ImageID, err error) {
	ctx := context.Background()

	if container.IsNoPull(params) {
		log.Debugf("Skipping image pull.")
	} else if err := client.PullImage(ctx, container); err != nil {
		return false, container.SafeImageID(), err
	}

	return client.HasNewImage(ctx, container)
}

func (client dockerClient) HasNewImage(ctx context.Context, container t.Container) (hasNew bool, latestImage t.ImageID, err error) {
	currentImageID := t.ImageID(container.ContainerInfo().Image)
	imageName := container.ImageName()

	newImageInfo, err := client.api.ImageInspect(ctx, imageName)
	if err != nil {
		return false, currentImageID, err
	}

	newImageID := t.ImageID(newImageInfo.ID)
	if newImageID == currentImageID {
		log.Debugf("No new images found for %s", container.Name())
		return false, currentImageID, nil
	}

	log.Infof("Found new %s image (%s)", imageName, newImageID.ShortID())
	return true, newImageID, nil
}

// PullImage pulls the latest image for the supplied container, optionally skipping if it's digest can be confirmed
// to match the one that the registry reports via a HEAD request
func (client dockerClient) PullImage(ctx context.Context, container t.Container) error {
	containerName := container.Name()
	imageName := container.ImageName()

	fields := log.Fields{
		"image":     imageName,
		"container": containerName,
	}

	if strings.HasPrefix(imageName, "sha256:") {
		return fmt.Errorf("container uses a pinned image, and cannot be updated by watchtower")
	}

	log.WithFields(fields).Debugf("Trying to load authentication credentials.")
	opts, err := registry.GetPullOptions(imageName)
	if err != nil {
		log.Debugf("Error loading authentication credentials %s", err)
		return err
	}
	if opts.RegistryAuth != "" {
		log.Debug("Credentials loaded")
	}

	log.WithFields(fields).Debugf("Checking if pull is needed")

	if match, err := digest.CompareDigest(container, opts.RegistryAuth); err != nil {
		headLevel := log.DebugLevel
		if client.WarnOnHeadPullFailed(container) {
			headLevel = log.WarnLevel
		}
		log.WithFields(fields).Logf(headLevel, "Could not do a head request for %q, falling back to regular pull.", imageName)
		log.WithFields(fields).Log(headLevel, "Reason: ", err)
	} else if match {
		log.Debug("No pull needed. Skipping image.")
		return nil
	} else {
		log.Debug("Digests did not match, doing a pull.")
	}

	log.WithFields(fields).Debugf("Pulling image")

	response, err := client.api.ImagePull(ctx, imageName, opts)
	if err != nil {
		log.Debugf("Error pulling image %s, %s", imageName, err)
		return err
	}

	defer response.Close()
	// the pull request will be aborted prematurely unless the response is read
	if _, err = io.ReadAll(response); err != nil {
		log.Error(err)
		return err
	}
	return nil
}

func (client dockerClient) RemoveImageByID(id t.ImageID) error {
	log.Infof("Removing image %s", id.ShortID())

	removed, err := client.api.ImageRemove(
		context.Background(),
		string(id),
		sdkClient.ImageRemoveOptions{
			Force: true,
		})

	if log.IsLevelEnabled(log.DebugLevel) {
		deleted := strings.Builder{}
		untagged := strings.Builder{}
		for _, item := range removed.Items {
			if item.Deleted != "" {
				if deleted.Len() > 0 {
					deleted.WriteString(`, `)
				}
				deleted.WriteString(t.ImageID(item.Deleted).ShortID())
			}
			if item.Untagged != "" {
				if untagged.Len() > 0 {
					untagged.WriteString(`, `)
				}
				untagged.WriteString(t.ImageID(item.Untagged).ShortID())
			}
		}
		fields := log.Fields{`deleted`: deleted.String(), `untagged`: untagged.String()}
		log.WithFields(fields).Debug("Image removal completed")
	}

	return err
}

func (client dockerClient) ExecuteCommand(containerID t.ContainerID, command string, timeout int) (SkipUpdate bool, err error) {
	bg := context.Background()
	clog := log.WithField("containerID", containerID)

	// Create the exec
	execConfig := sdkClient.ExecCreateOptions{
		TTY: true,
		Cmd: []string{"sh", "-c", command},
	}

	exec, err := client.api.ExecCreate(bg, string(containerID), execConfig)
	if err != nil {
		return false, err
	}

	response, attachErr := client.api.ExecAttach(bg, exec.ID, sdkClient.ExecAttachOptions{TTY: true})
	if attachErr != nil {
		clog.Errorf("Failed to extract command exec logs: %v", attachErr)
	}

	// Run the exec
	execStartCheck := sdkClient.ExecStartOptions{Detach: false, TTY: true}
	_, err = client.api.ExecStart(bg, exec.ID, execStartCheck)
	if err != nil {
		return false, err
	}

	var output string
	if attachErr == nil {
		defer response.Close()
		var writer bytes.Buffer
		written, err := writer.ReadFrom(response.Reader)
		if err != nil {
			clog.Error(err)
		} else if written > 0 {
			output = strings.TrimSpace(writer.String())
		}
	}

	// Inspect the exec to get the exit code and print a message if the
	// exit code is not success.
	skipUpdate, err := client.waitForExecOrTimeout(bg, exec.ID, output, timeout)
	if err != nil {
		return true, err
	}

	return skipUpdate, nil
}

func (client dockerClient) waitForExecOrTimeout(bg context.Context, ID string, execOutput string, timeout int) (SkipUpdate bool, err error) {
	const ExTempFail = 75
	var ctx context.Context
	var cancel context.CancelFunc

	if timeout > 0 {
		ctx, cancel = context.WithTimeout(bg, time.Duration(timeout)*time.Minute)
		defer cancel()
	} else {
		ctx = bg
	}

	for {
		execInspect, err := client.api.ExecInspect(ctx, ID, sdkClient.ExecInspectOptions{})

		//goland:noinspection GoNilness
		log.WithFields(log.Fields{
			"exit-code":    execInspect.ExitCode,
			"exec-id":      execInspect.ID,
			"running":      execInspect.Running,
			"container-id": execInspect.ContainerID,
		}).Debug("Awaiting timeout or completion")

		if err != nil {
			return false, err
		}
		if execInspect.Running {
			time.Sleep(1 * time.Second)
			continue
		}
		if len(execOutput) > 0 {
			log.Infof("Command output:\n%v", execOutput)
		}

		if execInspect.ExitCode == ExTempFail {
			return true, nil
		}

		if execInspect.ExitCode > 0 {
			return false, fmt.Errorf("command exited with code %v  %s", execInspect.ExitCode, execOutput)
		}
		break
	}
	return false, nil
}

func (client dockerClient) waitForStopOrTimeout(c t.Container, waitTime time.Duration) error {
	bg := context.Background()
	timeout := time.After(waitTime)

	for {
		select {
		case <-timeout:
			return nil
		default:
			if ci, err := client.api.ContainerInspect(bg, string(c.ID()), sdkClient.ContainerInspectOptions{}); err != nil {
				return err
			} else if !ci.Container.State.Running {
				return nil
			}
		}
		time.Sleep(1 * time.Second)
	}
}
