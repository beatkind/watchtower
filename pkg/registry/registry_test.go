package registry_test

import (
	"github.com/beatkind/watchtower/v2/internal/actions/mocks"
	unit "github.com/beatkind/watchtower/v2/pkg/registry"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"time"
)

var _ = Describe("Registry", func() {
	Describe("GetPullOptions", func() {
		BeforeEach(func() {
			GinkgoT().Setenv("REPO_USER", "")
			GinkgoT().Setenv("REPO_PASS", "")
			GinkgoT().Setenv("DOCKER_CONFIG", GinkgoT().TempDir())
		})
		It("should pass on the configured credentials", func() {
			GinkgoT().Setenv("REPO_USER", "containrrr-user")
			GinkgoT().Setenv("REPO_PASS", "containrrr-pass")
			expected, err := unit.EncodedEnvAuth()
			Expect(err).NotTo(HaveOccurred())

			opts, err := unit.GetPullOptions("ghcr.io/prefix/imagename:latest")
			Expect(err).NotTo(HaveOccurred())
			Expect(opts.RegistryAuth).To(Equal(expected))
		})
		It("should not set any credentials when none are configured", func() {
			opts, err := unit.GetPullOptions("ghcr.io/prefix/imagename:latest")
			Expect(err).NotTo(HaveOccurred())
			Expect(opts.RegistryAuth).To(BeEmpty())
		})
		It("should return an error for an invalid image name", func() {
			_, err := unit.GetPullOptions("")
			Expect(err).To(HaveOccurred())
		})
	})
	Describe("WarnOnAPIConsumption", func() {
		When("Given a container with an image from ghcr.io", func() {
			It("should want to warn", func() {
				Expect(testContainerWithImage("ghcr.io/containrrr/watchtower")).To(BeTrue())
			})
		})
		When("Given a container with an image implicitly from dockerhub", func() {
			It("should want to warn", func() {
				Expect(testContainerWithImage("docker:latest")).To(BeTrue())
			})
		})
		When("Given a container with an image explicitly from dockerhub", func() {
			It("should want to warn", func() {
				Expect(testContainerWithImage("index.docker.io/docker:latest")).To(BeTrue())
				Expect(testContainerWithImage("docker.io/docker:latest")).To(BeTrue())
			})
		})
		When("Given a container with an image from some other registry", func() {
			It("should not want to warn", func() {
				Expect(testContainerWithImage("docker.fsf.org/docker:latest")).To(BeFalse())
				Expect(testContainerWithImage("altavista.com/docker:latest")).To(BeFalse())
				Expect(testContainerWithImage("gitlab.com/docker:latest")).To(BeFalse())
			})
		})
	})
})

func testContainerWithImage(imageName string) bool {
	container := mocks.CreateMockContainer("", "", imageName, time.Now())
	return unit.WarnOnAPIConsumption(container)
}
