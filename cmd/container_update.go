package cmd

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/pkg/errors"
	"github.com/pterm/pterm"
	"github.com/qovery/qovery-cli/utils"
	"github.com/qovery/qovery-client-go"
	"github.com/spf13/cobra"
)

var containerUpdateCmd = &cobra.Command{
	Use:   "update",
	Short: "Update a container",
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		tokenType, token, err := utils.GetAccessToken(false)
		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}

		client := utils.GetQoveryClient(tokenType, token)
		_, _, envId, err := getOrganizationProjectEnvironmentContextResourcesIds(client)
		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}

		containers, _, err := client.ContainersAPI.ListContainer(context.Background(), envId).Execute()
		if err != nil {
			utils.PrintlnError(err)
			os.Exit(1)
		}

		container := utils.FindByContainerName(containers.GetResults(), containerName)

		if container == nil {
			utils.PrintlnError(fmt.Errorf("container %s not found", containerName))
			utils.PrintlnInfo("You can list all containers with: qovery container list")
			os.Exit(1)
		}

		imageName := container.ImageName
		if containerImageName != "" {
			imageName = containerImageName
		}

		tag := container.Tag
		if containerTag != "" {
			tag = containerTag
		}

		req := containerEditRequest(container, imageName, tag)
		applyContainerAutoFlags(cmd, &req)

		_, res, err := client.ContainerMainCallsAPI.EditContainer(context.Background(), container.Id).ContainerRequest(req).Execute()
		if err != nil {
			// print http body error message
			if res.StatusCode != 200 {
				result, _ := io.ReadAll(res.Body)
				utils.PrintlnError(errors.Errorf("status code: %s ; body: %s", res.Status, string(result)))
			}

			utils.PrintlnError(err)

			os.Exit(1)
		}

		utils.Println(fmt.Sprintf("Container %s updated!", pterm.FgBlue.Sprintf("%s", containerName)))
	},
}

func init() {
	containerCmd.AddCommand(containerUpdateCmd)
	containerUpdateCmd.Flags().StringVarP(&organizationName, "organization", "", "", "Organization Name")
	containerUpdateCmd.Flags().StringVarP(&projectName, "project", "", "", "Project Name")
	containerUpdateCmd.Flags().StringVarP(&environmentName, "environment", "", "", "Environment Name")
	containerUpdateCmd.Flags().StringVarP(&containerName, "container", "n", "", "Container Name")
	containerUpdateCmd.Flags().StringVarP(&containerImageName, "image-name", "", "", "Container Image Name")
	containerUpdateCmd.Flags().StringVarP(&containerTag, "tag", "", "", "Container Tag")
	containerUpdateCmd.Flags().BoolVarP(&containerAutoDeploy, "auto-deploy", "", false, "Deploy on every push to the branch (container built from Git) or on a new image tag")
	containerUpdateCmd.Flags().BoolVarP(&containerAutoPreview, "auto-preview", "", false, "Add the service to pull-request preview environments; previews build pull-request code with the environment's secrets")

	_ = containerUpdateCmd.MarkFlagRequired("container")
}

// containerEditRequest is the ContainerRequest of container from its stored values, running imageName:tag.
func containerEditRequest(container *qovery.ContainerResponse, imageName string, tag string) qovery.ContainerRequest {
	var storage []qovery.ServiceStorageRequestStorageInner
	for _, s := range container.Storage {
		storage = append(storage, qovery.ServiceStorageRequestStorageInner{
			Id:         &s.Id,
			Type:       s.Type,
			Size:       s.Size,
			MountPoint: s.MountPoint,
		})
	}

	var ports []qovery.ServicePortRequestPortsInner
	for _, p := range container.Ports {
		ports = append(ports, qovery.ServicePortRequestPortsInner{
			Name:               p.Name,
			InternalPort:       p.InternalPort,
			ExternalPort:       p.ExternalPort,
			PubliclyAccessible: p.PubliclyAccessible,
			IsDefault:          p.IsDefault,
			Protocol:           &p.Protocol,
		})
	}

	return qovery.ContainerRequest{
		Storage:             storage,
		Ports:               ports,
		Name:                container.Name,
		Description:         container.Description,
		RegistryId:          &container.Registry.Id,
		ImageName:           &imageName,
		Tag:                 &tag,
		Arguments:           container.Arguments,
		Entrypoint:          container.Entrypoint,
		Cpu:                 utils.Int32(container.Cpu),
		Memory:              utils.Int32(container.Memory),
		MinRunningInstances: utils.Int32(container.MinRunningInstances),
		MaxRunningInstances: utils.Int32(container.MaxRunningInstances),
		Healthchecks:        container.Healthchecks,
		AutoPreview:         utils.Bool(container.AutoPreview),
		AutoDeploy:          *qovery.NewNullableBool(container.AutoDeploy),
		Autoscaling:         utils.ConvertAutoscalingResponseToRequest(container.Autoscaling),
	}
}

func applyContainerAutoFlags(cmd *cobra.Command, req *qovery.ContainerRequest) {
	if cmd.Flags().Changed("auto-deploy") {
		req.AutoDeploy = *qovery.NewNullableBool(&containerAutoDeploy)
	}
	if cmd.Flags().Changed("auto-preview") {
		req.AutoPreview = &containerAutoPreview
	}
}
