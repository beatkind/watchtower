package mocks

import (
	"errors"
	"fmt"
	"time"

	t "github.com/beatkind/watchtower/v2/pkg/types"
)

// MockClient is a mock that passes as a watchtower Client
type MockClient struct {
	TestData      *TestData
	pullImages    bool
	removeVolumes bool
}

// TestData is the data used to perform the test
type TestData struct {
	TriedToRemoveImageCount int
	NameOfContainerToKeep   string
	Containers              []t.Container
	Staleness               map[string]bool
	// StartContainerError, when set, is returned by StartContainer, together with CreatedContainerID
	StartContainerError error
	// CreatedContainerID is the ID returned by StartContainer
	CreatedContainerID t.ContainerID
	// FailRenameTo makes RenameContainer fail when called with this name
	FailRenameTo string
	// RenamedTo records the names passed to RenameContainer, in order
	RenamedTo []string
	// LookupOnlyContainers can be resolved by GetContainer, but are not returned by ListContainers
	LookupOnlyContainers []t.Container
	// StoppedContainers records the names of containers passed to StopContainer, in order
	StoppedContainers []string
}

// TriedToRemoveImage is a test helper function to check whether RemoveImageByID has been called
func (testdata *TestData) TriedToRemoveImage() bool {
	return testdata.TriedToRemoveImageCount > 0
}

// CreateMockClient creates a mock watchtower Client for usage in tests
func CreateMockClient(data *TestData, pullImages bool, removeVolumes bool) MockClient {
	return MockClient{
		data,
		pullImages,
		removeVolumes,
	}
}

// ListContainers is a mock method returning the provided container testdata
func (client MockClient) ListContainers(_ t.Filter) ([]t.Container, error) {
	return client.TestData.Containers, nil
}

// StopContainer is a mock method
func (client MockClient) StopContainer(c t.Container, _ time.Duration) error {
	client.TestData.StoppedContainers = append(client.TestData.StoppedContainers, c.Name())
	if c.Name() == client.TestData.NameOfContainerToKeep {
		return errors.New("tried to stop the instance we want to keep")
	}
	return nil
}

// StartContainer is a mock method
func (client MockClient) StartContainer(_ t.Container) (t.ContainerID, error) {
	return client.TestData.CreatedContainerID, client.TestData.StartContainerError
}

// RenameContainer is a mock method
func (client MockClient) RenameContainer(_ t.Container, newName string) error {
	client.TestData.RenamedTo = append(client.TestData.RenamedTo, newName)
	if client.TestData.FailRenameTo != "" && newName == client.TestData.FailRenameTo {
		return errors.New("rename failed")
	}
	return nil
}

// RemoveImageByID increments the TriedToRemoveImageCount on being called
func (client MockClient) RemoveImageByID(_ t.ImageID) error {
	client.TestData.TriedToRemoveImageCount++
	return nil
}

// GetContainer is a mock method
func (client MockClient) GetContainer(id t.ContainerID) (t.Container, error) {
	for _, c := range append(client.TestData.Containers, client.TestData.LookupOnlyContainers...) {
		if c.ID() == id {
			return c, nil
		}
	}
	return client.TestData.Containers[0], nil
}

// ExecuteCommand is a mock method
func (client MockClient) ExecuteCommand(_ t.ContainerID, command string, _ int) (SkipUpdate bool, err error) {
	switch command {
	case "/PreUpdateReturn0.sh":
		return false, nil
	case "/PreUpdateReturn1.sh":
		return false, fmt.Errorf("command exited with code 1")
	case "/PreUpdateReturn75.sh":
		return true, nil
	default:
		return false, nil
	}
}

// IsContainerStale is true if not explicitly stated in TestData for the mock client
func (client MockClient) IsContainerStale(cont t.Container, params t.UpdateParams) (bool, t.ImageID, error) {
	stale, found := client.TestData.Staleness[cont.Name()]
	if !found {
		stale = true
	}
	return stale, "", nil
}

// WarnOnHeadPullFailed is always true for the mock client
func (client MockClient) WarnOnHeadPullFailed(_ t.Container) bool {
	return true
}
