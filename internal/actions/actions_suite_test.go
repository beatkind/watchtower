package actions_test

import (
	"testing"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/beatkind/watchtower/v2/internal/actions"
	"github.com/beatkind/watchtower/v2/pkg/types"
	dockerContainer "github.com/docker/docker/api/types/container"

	. "github.com/beatkind/watchtower/v2/internal/actions/mocks"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestActions(t *testing.T) {
	RegisterFailHandler(Fail)
	logrus.SetOutput(GinkgoWriter)
	RunSpecs(t, "Actions Suite")
}

var _ = Describe("the actions package", func() {
	Describe("the check prerequisites method", func() {
		When("given an empty array", func() {
			It("should not do anything", func() {
				client := CreateMockClient(
					&TestData{},
					// pullImages:
					false,
					// removeVolumes:
					false,
				)
				Expect(actions.CheckForMultipleWatchtowerInstances(client, false, "")).To(Succeed())
			})
		})
		When("given an array of one", func() {
			It("should not do anything", func() {
				client := CreateMockClient(
					&TestData{
						Containers: []types.Container{
							CreateMockContainer(
								"test-container",
								"test-container",
								"watchtower",
								time.Now()),
						},
					},
					// pullImages:
					false,
					// removeVolumes:
					false,
				)
				Expect(actions.CheckForMultipleWatchtowerInstances(client, false, "")).To(Succeed())
			})
		})
		When("given multiple containers", func() {
			var client MockClient
			BeforeEach(func() {
				client = CreateMockClient(
					&TestData{
						NameOfContainerToKeep: "test-container-02",
						Containers: []types.Container{
							CreateMockContainer(
								"test-container-01",
								"test-container-01",
								"watchtower",
								time.Now().AddDate(0, 0, -1)),
							CreateMockContainer(
								"test-container-02",
								"test-container-02",
								"watchtower",
								time.Now()),
						},
					},
					// pullImages:
					false,
					// removeVolumes:
					false,
				)
			})

			It("should stop all but the latest one", func() {
				err := actions.CheckForMultipleWatchtowerInstances(client, false, "")
				Expect(err).NotTo(HaveOccurred())
			})
		})
		When("given a running instance and newer instances that are not running", func() {
			It("should not stop the running instance", func() {
				data := &TestData{
					NameOfContainerToKeep: "/watchtower",
					Containers: []types.Container{
						CreateMockContainerWithConfig(
							"running", "/watchtower", "watchtower", true, false,
							time.Now().AddDate(0, 0, -1), &dockerContainer.Config{}),
						CreateMockContainerWithConfig(
							"created-01", "/HAJsXGyIpARBfXjfVFJAiGdkSVAXzWZQ", "watchtower", false, false,
							time.Now(), &dockerContainer.Config{}),
						CreateMockContainerWithConfig(
							"created-02", "/XncGLIAlWkBpKygXvXqDLHPBddGluvdh", "watchtower", false, false,
							time.Now(), &dockerContainer.Config{}),
					},
				}
				client := CreateMockClient(data, false, false)
				Expect(actions.CheckForMultipleWatchtowerInstances(client, false, "")).To(Succeed())
				Expect(data.StoppedContainers).To(BeEmpty())
			})
		})
		When("deciding whether to cleanup images", func() {
			var client MockClient
			BeforeEach(func() {
				client = CreateMockClient(
					&TestData{
						Containers: []types.Container{
							CreateMockContainer(
								"test-container-01",
								"test-container-01",
								"watchtower",
								time.Now().AddDate(0, 0, -1)),
							CreateMockContainer(
								"test-container-02",
								"test-container-02",
								"watchtower",
								time.Now()),
						},
					},
					// pullImages:
					false,
					// removeVolumes:
					false,
				)
			})
			It("should try to delete the image if the cleanup flag is true", func() {
				err := actions.CheckForMultipleWatchtowerInstances(client, true, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(client.TestData.TriedToRemoveImage()).To(BeTrue())
			})
			It("should not try to delete the image if the cleanup flag is false", func() {
				err := actions.CheckForMultipleWatchtowerInstances(client, false, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(client.TestData.TriedToRemoveImage()).To(BeFalse())
			})
		})
	})
})
