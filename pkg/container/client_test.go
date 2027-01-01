package container

import (
	"time"

	"github.com/moby/moby/api/types/network"

	"github.com/beatkind/watchtower/v2/internal/util"
	"github.com/beatkind/watchtower/v2/pkg/container/mocks"
	"github.com/beatkind/watchtower/v2/pkg/filters"
	t "github.com/beatkind/watchtower/v2/pkg/types"

	cerrdefs "github.com/containerd/errdefs"
	dockerContainer "github.com/moby/moby/api/types/container"
	cli "github.com/moby/moby/client"
	"github.com/onsi/gomega/gbytes"
	"github.com/onsi/gomega/ghttp"
	"github.com/sirupsen/logrus"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	gt "github.com/onsi/gomega/types"

	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
)

var _ = Describe("the client", func() {
	var docker *cli.Client
	var mockServer *ghttp.Server
	BeforeEach(func() {
		mockServer = ghttp.NewServer()
		docker, _ = cli.New(
			cli.WithHost(mockServer.URL()),
			cli.WithHTTPClient(mockServer.HTTPTestServer.Client()),
			// Pinned like in production, which also avoids a version negotiation request
			cli.WithAPIVersion("1.44"))
	})
	AfterEach(func() {
		mockServer.Close()
	})
	Describe("WarnOnHeadPullFailed", func() {
		containerUnknown := MockContainer(WithImageName("unknown.repo/prefix/imagename:latest"))
		containerKnown := MockContainer(WithImageName("docker.io/prefix/imagename:latest"))

		When(`warn on head failure is set to "always"`, func() {
			c := dockerClient{ClientOptions: ClientOptions{WarnOnHeadFailed: WarnAlways}}
			It("should always return true", func() {
				Expect(c.WarnOnHeadPullFailed(containerUnknown)).To(BeTrue())
				Expect(c.WarnOnHeadPullFailed(containerKnown)).To(BeTrue())
			})
		})
		When(`warn on head failure is set to "auto"`, func() {
			c := dockerClient{ClientOptions: ClientOptions{WarnOnHeadFailed: WarnAuto}}
			It("should return false for unknown repos", func() {
				Expect(c.WarnOnHeadPullFailed(containerUnknown)).To(BeFalse())
			})
			It("should return true for known repos", func() {
				Expect(c.WarnOnHeadPullFailed(containerKnown)).To(BeTrue())
			})
		})
		When(`warn on head failure is set to "never"`, func() {
			c := dockerClient{ClientOptions: ClientOptions{WarnOnHeadFailed: WarnNever}}
			It("should never return true", func() {
				Expect(c.WarnOnHeadPullFailed(containerUnknown)).To(BeFalse())
				Expect(c.WarnOnHeadPullFailed(containerKnown)).To(BeFalse())
			})
		})
	})
	When("pulling the latest image", func() {
		When("the image consist of a pinned hash", func() {
			It("should gracefully fail with a useful message", func() {
				c := dockerClient{}
				pinnedContainer := MockContainer(WithImageName("sha256:fa5269854a5e615e51a72b17ad3fd1e01268f278a6684c8ed3c5f0cdce3f230b"))
				err := c.PullImage(context.Background(), pinnedContainer)
				Expect(err).To(MatchError(`container uses a pinned image, and cannot be updated by watchtower`))
			})
		})
	})
	When("removing a running container", func() {
		When("the container still exist after stopping", func() {
			It("should attempt to remove the container", func() {
				container := MockContainer(WithContainerState(dockerContainer.State{Running: true}))
				containerStopped := MockContainer(WithContainerState(dockerContainer.State{Running: false}))

				cid := container.ContainerInfo().ID
				mockServer.AppendHandlers(
					mocks.KillContainerHandler(cid, mocks.Found),
					mocks.GetContainerHandler(cid, containerStopped.ContainerInfo()),
					mocks.RemoveContainerHandler(cid, mocks.Found),
					mocks.GetContainerHandler(cid, nil),
				)

				Expect(dockerClient{api: docker}.StopContainer(container, time.Minute)).To(Succeed())
			})
		})
		When("the container does not exist after stopping", func() {
			It("should not cause an error", func() {
				container := MockContainer(WithContainerState(dockerContainer.State{Running: true}))

				cid := container.ContainerInfo().ID
				mockServer.AppendHandlers(
					mocks.KillContainerHandler(cid, mocks.Found),
					mocks.GetContainerHandler(cid, nil),
					mocks.RemoveContainerHandler(cid, mocks.Missing),
				)

				Expect(dockerClient{api: docker}.StopContainer(container, time.Minute)).To(Succeed())
			})
		})
	})
	When("removing a image", func() {
		When("debug logging is enabled", func() {
			It("should log removed and untagged images", func() {
				imageA := util.GenerateRandomSHA256()
				imageAParent := util.GenerateRandomSHA256()
				images := map[string][]string{imageA: {imageAParent}}
				mockServer.AppendHandlers(mocks.RemoveImageHandler(images))
				c := dockerClient{api: docker}

				resetLogrus, logbuf := captureLogrus(logrus.DebugLevel)
				defer resetLogrus()

				Expect(c.RemoveImageByID(t.ImageID(imageA))).To(Succeed())

				shortA := t.ImageID(imageA).ShortID()
				shortAParent := t.ImageID(imageAParent).ShortID()

				Eventually(logbuf).Should(gbytes.Say(`deleted="%v, %v" untagged="?%v"?`, shortA, shortAParent, shortA))
			})
		})
		When("image is not found", func() {
			It("should return an error", func() {
				image := util.GenerateRandomSHA256()
				mockServer.AppendHandlers(mocks.RemoveImageHandler(nil))
				c := dockerClient{api: docker}

				err := c.RemoveImageByID(t.ImageID(image))
				Expect(cerrdefs.IsNotFound(err)).To(BeTrue())
			})
		})
	})
	When("listing containers", func() {
		When("no filter is provided", func() {
			It("should return all available containers", func() {
				mockServer.AppendHandlers(mocks.ListContainersHandler("running"))
				mockServer.AppendHandlers(mocks.GetContainerHandlers(&mocks.Watchtower, &mocks.Running)...)
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{},
				}
				containers, err := client.ListContainers(filters.NoFilter)
				Expect(err).NotTo(HaveOccurred())
				Expect(containers).To(HaveLen(2))
			})
		})
		When("a filter matching nothing", func() {
			It("should return an empty array", func() {
				mockServer.AppendHandlers(mocks.ListContainersHandler("running"))
				mockServer.AppendHandlers(mocks.GetContainerHandlers(&mocks.Watchtower, &mocks.Running)...)
				filter := filters.FilterByNames([]string{"lollercoaster"}, filters.NoFilter)
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{},
				}
				containers, err := client.ListContainers(filter)
				Expect(err).NotTo(HaveOccurred())
				Expect(containers).To(BeEmpty())
			})
		})
		When("a watchtower filter is provided", func() {
			It("should return only the watchtower container", func() {
				mockServer.AppendHandlers(mocks.ListContainersHandler("running"))
				mockServer.AppendHandlers(mocks.GetContainerHandlers(&mocks.Watchtower, &mocks.Running)...)
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{},
				}
				containers, err := client.ListContainers(filters.WatchtowerContainersFilter)
				Expect(err).NotTo(HaveOccurred())
				Expect(containers).To(ConsistOf(withContainerImageName(Equal("containrrr/watchtower:latest"))))
			})
		})
		When(`include stopped is enabled`, func() {
			It("should return both stopped and running containers", func() {
				mockServer.AppendHandlers(mocks.ListContainersHandler("running", "exited", "created"))
				mockServer.AppendHandlers(mocks.GetContainerHandlers(&mocks.Stopped, &mocks.Watchtower, &mocks.Running)...)
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{IncludeStopped: true},
				}
				containers, err := client.ListContainers(filters.NoFilter)
				Expect(err).NotTo(HaveOccurred())
				Expect(containers).To(ContainElement(havingRunningState(false)))
			})
		})
		When(`include restarting is enabled`, func() {
			It("should return both restarting and running containers", func() {
				mockServer.AppendHandlers(mocks.ListContainersHandler("running", "restarting"))
				mockServer.AppendHandlers(mocks.GetContainerHandlers(&mocks.Watchtower, &mocks.Running, &mocks.Restarting)...)
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{IncludeRestarting: true},
				}
				containers, err := client.ListContainers(filters.NoFilter)
				Expect(err).NotTo(HaveOccurred())
				Expect(containers).To(ContainElement(havingRestartingState(true)))
			})
		})
		When(`include restarting is disabled`, func() {
			It("should not return restarting containers", func() {
				mockServer.AppendHandlers(mocks.ListContainersHandler("running"))
				mockServer.AppendHandlers(mocks.GetContainerHandlers(&mocks.Watchtower, &mocks.Running)...)
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{IncludeRestarting: false},
				}
				containers, err := client.ListContainers(filters.NoFilter)
				Expect(err).NotTo(HaveOccurred())
				Expect(containers).NotTo(ContainElement(havingRestartingState(true)))
			})
		})
		When(`a container uses container network mode`, func() {
			When(`the network container can be resolved`, func() {
				It("should return the container name instead of the ID", func() {
					consumerContainerRef := mocks.NetConsumerOK
					mockServer.AppendHandlers(mocks.GetContainerHandlers(&consumerContainerRef)...)
					client := dockerClient{
						api:           docker,
						ClientOptions: ClientOptions{},
					}
					container, err := client.GetContainer(consumerContainerRef.ContainerID())
					Expect(err).NotTo(HaveOccurred())
					networkMode := container.ContainerInfo().HostConfig.NetworkMode
					Expect(networkMode.ConnectedContainer()).To(Equal(mocks.NetSupplierContainerName))
				})
			})
			When(`the network container cannot be resolved`, func() {
				It("should still return the container ID", func() {
					consumerContainerRef := mocks.NetConsumerInvalidSupplier
					mockServer.AppendHandlers(mocks.GetContainerHandlers(&consumerContainerRef)...)
					client := dockerClient{
						api:           docker,
						ClientOptions: ClientOptions{},
					}
					container, err := client.GetContainer(consumerContainerRef.ContainerID())
					Expect(err).NotTo(HaveOccurred())
					networkMode := container.ContainerInfo().HostConfig.NetworkMode
					Expect(networkMode.ConnectedContainer()).To(Equal(mocks.NetSupplierNotFoundID))
				})
			})
		})
	})
	When("inspecting a container whose image is missing", func() {
		It("should return the container without image info", func() {
			container := MockContainer()
			cid := container.ContainerInfo().ID
			mockServer.AppendHandlers(
				mocks.GetContainerHandler(cid, container.ContainerInfo()),
				ghttp.RespondWithJSONEncoded(http.StatusNotFound, map[string]string{"message": "No such image: image"}),
			)

			found, err := dockerClient{api: docker}.GetContainer(t.ContainerID(cid))
			Expect(err).NotTo(HaveOccurred())
			Expect(found.ID()).To(Equal(t.ContainerID(cid)))
			Expect(found.HasImageInfo()).To(BeFalse())
		})
	})
	When("renaming a container", func() {
		It("should request the new name", func() {
			container := MockContainer()
			mockServer.AppendHandlers(ghttp.CombineHandlers(
				ghttp.VerifyRequest(http.MethodPost, HaveSuffix("/containers/%s/rename", container.ID()), "name=new-name"),
				ghttp.RespondWith(http.StatusNoContent, nil),
			))

			Expect(dockerClient{api: docker}.RenameContainer(container, "new-name")).To(Succeed())
			Expect(mockServer.ReceivedRequests()).To(HaveLen(1))
		})
	})
	Describe("HasNewImage", func() {
		respondWithImage := func(id string) {
			mockServer.AppendHandlers(ghttp.RespondWithJSONEncoded(http.StatusOK, map[string]string{"Id": id}))
		}
		It("should report an image with another ID as new", func() {
			respondWithImage("new_image")
			hasNew, latest, err := dockerClient{api: docker}.HasNewImage(context.Background(), MockContainer(WithImageName("prefix/imagename:latest")))
			Expect(err).NotTo(HaveOccurred())
			Expect(hasNew).To(BeTrue())
			Expect(latest).To(Equal(t.ImageID("new_image")))
		})
		It("should not report the image the container already uses", func() {
			respondWithImage("image")
			hasNew, latest, err := dockerClient{api: docker}.HasNewImage(context.Background(), MockContainer(WithImageName("prefix/imagename:latest")))
			Expect(err).NotTo(HaveOccurred())
			Expect(hasNew).To(BeFalse())
			Expect(latest).To(Equal(t.ImageID("image")))
		})
	})
	Describe("configuredMacAddressFromRaw", func() {
		It("should ignore an address that can not be parsed", func() {
			resetLogrus, logbuf := captureLogrus(logrus.WarnLevel)
			defer resetLogrus()

			Expect(configuredMacAddressFromRaw([]byte(`{"Config":{"MacAddress":"invalid"}}`))).To(BeEmpty())
			Eventually(logbuf).Should(gbytes.Say("Unable to read the configured MAC address"))
		})
	})
	Describe(`ExecuteCommand`, func() {
		When(`logging`, func() {
			It("should include container id field", func() {
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{},
				}

				// Capture logrus output in buffer
				resetLogrus, logbuf := captureLogrus(logrus.DebugLevel)
				defer resetLogrus()

				user := ""
				containerID := t.ContainerID("ex-cont-id")
				execID := "ex-exec-id"
				cmd := "exec-cmd"

				mockServer.AppendHandlers(
					// API.ContainerExecCreate
					ghttp.CombineHandlers(
						ghttp.VerifyRequest("POST", HaveSuffix("containers/%v/exec", containerID)),
						ghttp.VerifyJSONRepresenting(dockerContainer.ExecCreateRequest{
							User: user,
							Tty:  true,
							Cmd: []string{
								"sh",
								"-c",
								cmd,
							},
						}),
						ghttp.RespondWithJSONEncoded(http.StatusOK, dockerContainer.ExecCreateResponse{ID: execID}),
					),
					// API.ContainerExecStart
					ghttp.CombineHandlers(
						ghttp.VerifyRequest("POST", HaveSuffix("exec/%v/start", execID)),
						ghttp.VerifyJSONRepresenting(dockerContainer.ExecStartRequest{
							Detach: false,
							Tty:    true,
						}),
						ghttp.RespondWith(http.StatusOK, nil),
					),
					// API.ContainerExecInspect
					ghttp.CombineHandlers(
						ghttp.VerifyRequest("GET", HaveSuffix("exec/ex-exec-id/json")),
						ghttp.RespondWithJSONEncoded(http.StatusOK, dockerContainer.ExecInspectResponse{
							ID:       execID,
							Running:  false,
							ExitCode: nil,
							ProcessConfig: &dockerContainer.ExecProcessConfig{
								Entrypoint: "sh",
								Arguments:  []string{"-c", cmd},
								User:       user,
							},
							ContainerID: string(containerID),
						}),
					),
				)

				_, err := client.ExecuteCommand(containerID, cmd, 1)
				Expect(err).NotTo(HaveOccurred())
				// Note: Since Execute requires opening up a raw TCP stream to the daemon for the output, this will fail
				// when using the mock API server. Regardless of the outcome, the log should include the container ID
				Eventually(logbuf).Should(gbytes.Say(`containerID="?ex-cont-id"?`))
			})
		})
	})
	Describe(`GetNetworkConfig`, func() {
		When(`providing a container with network aliases`, func() {
			It(`should omit the container ID alias`, func() {
				client := dockerClient{
					api:           docker,
					ClientOptions: ClientOptions{IncludeRestarting: false},
				}
				container := MockContainer(WithImageName("docker.io/prefix/imagename:latest"))

				aliases := []string{"One", "Two", container.ID().ShortID(), "Four"}
				endpoints := map[string]*network.EndpointSettings{
					`test`: {Aliases: aliases},
				}
				container.containerInfo.NetworkSettings = &dockerContainer.NetworkSettings{Networks: endpoints}
				Expect(container.ContainerInfo().NetworkSettings.Networks[`test`].Aliases).To(Equal(aliases))
				Expect(client.GetNetworkConfig(container).EndpointsConfig[`test`].Aliases).To(Equal([]string{"One", "Two", "Four"}))
			})
		})
		When(`the endpoints report a MAC address`, func() {
			mac := network.HardwareAddr{0x02, 0x42, 0xac, 0x11, 0x00, 0x02}
			clientWithVersion := func(version string) dockerClient {
				api, _ := cli.New(
					cli.WithHost(mockServer.URL()),
					cli.WithHTTPClient(mockServer.HTTPTestServer.Client()),
					cli.WithAPIVersion(version))
				return dockerClient{api: api}
			}
			// endpointsWithMac returns a container attached to the given networks, each reporting a MAC address.
			// configuredMac is what inspect reports as the configured MAC address of the main network.
			endpointsWithMac := func(mode dockerContainer.NetworkMode, configuredMac network.HardwareAddr, networks ...string) *Container {
				container := MockContainer(WithImageName("docker.io/prefix/imagename:latest"))
				container.containerInfo.HostConfig.NetworkMode = mode
				container.configuredMac = configuredMac
				endpoints := map[string]*network.EndpointSettings{}
				for _, name := range networks {
					endpoints[name] = &network.EndpointSettings{MacAddress: mac}
				}
				container.containerInfo.NetworkSettings = &dockerContainer.NetworkSettings{Networks: endpoints}
				return container
			}
			It(`should drop it when the API version is lower than 1.44`, func() {
				container := endpointsWithMac("test", mac, "test")

				Expect(clientWithVersion("1.43").GetNetworkConfig(container).EndpointsConfig[`test`].MacAddress).To(BeEmpty())
				// the inspected container info must be left untouched
				Expect(container.ContainerInfo().NetworkSettings.Networks[`test`].MacAddress).To(Equal(mac))
			})
			It(`should keep a configured address of the main network`, func() {
				container := endpointsWithMac("test", mac, "test")

				Expect(clientWithVersion("1.44").GetNetworkConfig(container).EndpointsConfig[`test`].MacAddress).To(Equal(mac))
			})
			It(`should keep a configured address of the default bridge network`, func() {
				for _, mode := range []dockerContainer.NetworkMode{"default", "bridge"} {
					container := endpointsWithMac(mode, mac, "bridge")

					Expect(clientWithVersion("1.44").GetNetworkConfig(container).EndpointsConfig[`bridge`].MacAddress).To(Equal(mac))
				}
			})
			It(`should drop an address that was generated by docker`, func() {
				container := endpointsWithMac("test", nil, "test")

				Expect(clientWithVersion("1.44").GetNetworkConfig(container).EndpointsConfig[`test`].MacAddress).To(BeEmpty())
			})
			It(`should drop the address of networks other than the main network`, func() {
				container := endpointsWithMac("test", mac, "test", "other")

				config := clientWithVersion("1.44").GetNetworkConfig(container)
				Expect(config.EndpointsConfig[`test`].MacAddress).To(Equal(mac))
				Expect(config.EndpointsConfig[`other`].MacAddress).To(BeEmpty())
			})
		})
	})
	Describe(`StartContainer`, func() {
		// The requests are built from what inspect reports, so the raw JSON is compared to notice
		// anything that gets lost in the SDK types
		When(`recreating an inspected container`, func() {
			const containerJSON = `{
				"Id": "old_id",
				"Name": "/web",
				"Image": "sha256:image_id",
				"State": {"Running": false},
				"Config": {
					"Image": "nginx:latest",
					"MacAddress": "02:42:ac:11:00:02",
					"ExposedPorts": {"80/tcp": {}, "53/udp": {}}
				},
				"HostConfig": {
					"NetworkMode": "web",
					"Dns": ["1.1.1.1", "2606:4700:4700::1111"],
					"PortBindings": {
						"80/tcp": [{"HostIp": "127.0.0.1", "HostPort": "8080"}],
						"53/udp": [{"HostIp": "", "HostPort": "5353"}],
						"443/tcp": [{"HostIp": "::1", "HostPort": "8443"}]
					}
				},
				"NetworkSettings": {
					"Networks": {
						"web": {
							"IPAMConfig": {"IPv4Address": "172.20.0.10"},
							"Aliases": ["www"],
							"MacAddress": "02:42:ac:11:00:02",
							"Gateway": "172.20.0.1",
							"IPAddress": "172.20.0.10",
							"IPv6Gateway": "",
							"GlobalIPv6Address": ""
						}
					}
				}
			}`
			recreate := func(containerJSON string) (body map[string]map[string]any) {
				mockServer.RouteToHandler(http.MethodGet, regexp.MustCompile(`/containers/old_id/json$`),
					ghttp.RespondWith(http.StatusOK, containerJSON))
				mockServer.RouteToHandler(http.MethodGet, regexp.MustCompile(`/images/sha256:image_id/json$`),
					ghttp.RespondWith(http.StatusOK, `{"Id": "sha256:image_id", "Config": {"ExposedPorts": {"80/tcp": {}}}}`))
				mockServer.RouteToHandler(http.MethodPost, regexp.MustCompile(`/containers/create$`),
					func(w http.ResponseWriter, r *http.Request) {
						request := map[string]json.RawMessage{}
						Expect(json.NewDecoder(r.Body).Decode(&request)).To(Succeed())
						body = map[string]map[string]any{"Config": {"ExposedPorts": request["ExposedPorts"]}}
						for _, key := range []string{"HostConfig", "NetworkingConfig"} {
							section := map[string]any{}
							Expect(json.Unmarshal(request[key], &section)).To(Succeed())
							body[key] = section
						}
						ghttp.RespondWithJSONEncoded(http.StatusCreated, dockerContainer.CreateResponse{ID: "new_id"})(w, r)
					})

				client := dockerClient{api: docker}
				container, err := client.GetContainer("old_id")
				Expect(err).NotTo(HaveOccurred())
				_, err = client.StartContainer(container)
				Expect(err).NotTo(HaveOccurred())
				return body
			}
			endpoint := func(body map[string]map[string]any) map[string]any {
				return body["NetworkingConfig"]["EndpointsConfig"].(map[string]any)["web"].(map[string]any)
			}

			It(`should keep the ports, DNS servers and network settings`, func() {
				body := recreate(containerJSON)

				Expect(json.Marshal(body["Config"]["ExposedPorts"])).To(MatchJSON(`{"80/tcp": {}, "53/udp": {}, "443/tcp": {}}`))
				Expect(json.Marshal(body["HostConfig"]["PortBindings"])).To(MatchJSON(`{
					"80/tcp": [{"HostIp": "127.0.0.1", "HostPort": "8080"}],
					"53/udp": [{"HostIp": "", "HostPort": "5353"}],
					"443/tcp": [{"HostIp": "::1", "HostPort": "8443"}]
				}`))
				Expect(body["HostConfig"]["Dns"]).To(ConsistOf("1.1.1.1", "2606:4700:4700::1111"))
				Expect(json.Marshal(endpoint(body)["IPAMConfig"])).To(MatchJSON(`{"IPv4Address": "172.20.0.10"}`))
				Expect(endpoint(body)["Aliases"]).To(ConsistOf("www"))
			})
			It(`should keep the configured MAC address`, func() {
				Expect(endpoint(recreate(containerJSON))["MacAddress"]).To(Equal("02:42:ac:11:00:02"))
			})
			It(`should not pin a MAC address that was generated by docker`, func() {
				generated := strings.Replace(containerJSON, `"MacAddress": "02:42:ac:11:00:02",`, ``, 1)
				Expect(endpoint(recreate(generated))["MacAddress"]).To(BeEmpty())
			})
		})
		When(`the old container was running`, func() {
			It(`should start the new container`, func() {
				container := MockContainer(
					WithImageName("docker.io/prefix/imagename:latest"),
					WithContainerState(dockerContainer.State{Running: true}))
				container.containerInfo.NetworkSettings = &dockerContainer.NetworkSettings{}
				mockServer.AppendHandlers(
					ghttp.CombineHandlers(
						ghttp.VerifyRequest(http.MethodPost, HaveSuffix("/containers/create")),
						ghttp.RespondWithJSONEncoded(http.StatusCreated, dockerContainer.CreateResponse{ID: "new_id"}),
					),
					ghttp.CombineHandlers(
						ghttp.VerifyRequest(http.MethodPost, HaveSuffix("/containers/new_id/start")),
						ghttp.RespondWith(http.StatusNoContent, nil),
					),
				)

				id, err := dockerClient{api: docker}.StartContainer(container)
				Expect(err).NotTo(HaveOccurred())
				Expect(id).To(Equal(t.ContainerID("new_id")))
				Expect(mockServer.ReceivedRequests()).To(HaveLen(2))
			})
		})
		When(`the container is attached to several networks`, func() {
			It(`should create it on the main network and only connect the other networks`, func() {
				container := MockContainer(WithImageName("docker.io/prefix/imagename:latest"))
				container.containerInfo.HostConfig.NetworkMode = "first"
				container.containerInfo.NetworkSettings = &dockerContainer.NetworkSettings{
					Networks: map[string]*network.EndpointSettings{
						`first`:  {},
						`second`: {},
					},
				}

				var created []string
				var connected []string
				mockServer.RouteToHandler(http.MethodPost, regexp.MustCompile(`^/v[\d.]+/containers/create$`),
					func(w http.ResponseWriter, r *http.Request) {
						var body struct {
							NetworkingConfig network.NetworkingConfig
						}
						Expect(json.NewDecoder(r.Body).Decode(&body)).To(Succeed())
						for name := range body.NetworkingConfig.EndpointsConfig {
							created = append(created, name)
						}
						ghttp.RespondWithJSONEncoded(http.StatusCreated, dockerContainer.CreateResponse{ID: "new_id"})(w, r)
					})
				mockServer.RouteToHandler(http.MethodPost, regexp.MustCompile(`^/v[\d.]+/networks/[^/]+/connect$`),
					func(w http.ResponseWriter, r *http.Request) {
						connected = append(connected, strings.Split(r.URL.Path, "/")[3])
						w.WriteHeader(http.StatusOK)
					})
				mockServer.RouteToHandler(http.MethodPost, regexp.MustCompile(`^/v[\d.]+/networks/[^/]+/disconnect$`),
					func(w http.ResponseWriter, r *http.Request) {
						Fail("the network passed on create must not be disconnected, as that drops its MAC address")
					})

				id, err := dockerClient{api: docker}.StartContainer(container)
				Expect(err).NotTo(HaveOccurred())
				Expect(id).To(Equal(t.ContainerID("new_id")))

				// the main network must be the one passed on create, so its MAC address is kept
				Expect(created).To(ConsistOf(`first`))
				Expect(connected).To(ConsistOf(`second`))
			})
		})
	})
})

// Capture logrus output in buffer
func captureLogrus(level logrus.Level) (func(), *gbytes.Buffer) {

	logbuf := gbytes.NewBuffer()

	origOut := logrus.StandardLogger().Out
	logrus.SetOutput(logbuf)

	origLev := logrus.StandardLogger().Level
	logrus.SetLevel(level)

	return func() {
		logrus.SetOutput(origOut)
		logrus.SetLevel(origLev)
	}, logbuf
}

// Gomega matcher helpers

func withContainerImageName(matcher gt.GomegaMatcher) gt.GomegaMatcher {
	return WithTransform(containerImageName, matcher)
}

func containerImageName(container t.Container) string {
	return container.ImageName()
}

func havingRestartingState(expected bool) gt.GomegaMatcher {
	return WithTransform(func(container t.Container) bool {
		return container.ContainerInfo().State.Restarting
	}, Equal(expected))
}

func havingRunningState(expected bool) gt.GomegaMatcher {
	return WithTransform(func(container t.Container) bool {
		return container.ContainerInfo().State.Running
	}, Equal(expected))
}
