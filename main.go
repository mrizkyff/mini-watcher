package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

type Service struct {
	Name          string `json:"name"`
	Image         string `json:"image"`
	ContainerName string `json:"container_name"`
	Port          string `json:"port"`
}

const interval = 1 * time.Minute

type dockerHubLoginResponse struct {
	Token string `json:"token"`
}

type dockerHubTagResponse struct {
	Images []struct {
		Digest string `json:"digest"`
	} `json:"images"`
}

func getDockerCredentials() (string, string, error) {
	username := os.Getenv("DOCKER_USERNAME")
	token := os.Getenv("DOCKER_TOKEN")
	if username == "" || token == "" {
		return "", "", fmt.Errorf("DOCKER_USERNAME and DOCKER_TOKEN must be set")
	}
	return username, token, nil
}

func dockerLogin() error {
	username, token, err := getDockerCredentials()
	if err != nil {
		return err
	}

	cmd := exec.Command("docker", "login", "-u", username, "--password-stdin")
	cmd.Stdin = strings.NewReader(token)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker login failed: %s", out.String())
	}

	return nil
}

func getDockerHubToken() (string, error) {
	username, password, err := getDockerCredentials()
	if err != nil {
		return "", err
	}

	loginBody, err := json.Marshal(map[string]string{
		"username": username,
		"password": password,
	})
	if err != nil {
		return "", err
	}

	response, err := http.Post(
		"https://hub.docker.com/v2/users/login/",
		"application/json",
		bytes.NewReader(loginBody),
	)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(response.Body)
		return "", fmt.Errorf("docker hub login failed: %s", strings.TrimSpace(string(responseBody)))
	}

	var loginResponse dockerHubLoginResponse
	if err := json.NewDecoder(response.Body).Decode(&loginResponse); err != nil {
		return "", err
	}

	if loginResponse.Token == "" {
		return "", fmt.Errorf("docker hub token not found")
	}

	return loginResponse.Token, nil
}

func parseImageReference(image string) (string, string, string, error) {
	imageWithoutDigest := strings.Split(image, "@")[0]
	tagParts := strings.SplitN(imageWithoutDigest, ":", 2)
	namePart := tagParts[0]
	tag := "latest"
	if len(tagParts) == 2 && tagParts[1] != "" {
		tag = tagParts[1]
	}

	nameParts := strings.Split(namePart, "/")
	if len(nameParts) != 2 {
		return "", "", "", fmt.Errorf("invalid image format: %s", image)
	}

	return nameParts[0], nameParts[1], tag, nil
}

func getRemoteDigest(image string) (string, error) {
	namespace, repository, tag, err := parseImageReference(image)
	if err != nil {
		return "", err
	}

	token, err := getDockerHubToken()
	if err != nil {
		return "", err
	}

	url := fmt.Sprintf("https://hub.docker.com/v2/repositories/%s/%s/tags/%s/", namespace, repository, tag)

	request, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "JWT "+token)

	client := &http.Client{}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody, _ := io.ReadAll(response.Body)
		return "", fmt.Errorf("cannot fetch remote digest for %s: %s", image, strings.TrimSpace(string(responseBody)))
	}

	var tagResponse dockerHubTagResponse
	if err := json.NewDecoder(response.Body).Decode(&tagResponse); err != nil {
		return "", err
	}
	if len(tagResponse.Images) == 0 {
		return "", fmt.Errorf("remote image digest not found for %s", image)
	}
	if tagResponse.Images[0].Digest == "" {
		return "", fmt.Errorf("remote image digest is empty for %s", image)
	}

	return tagResponse.Images[0].Digest, nil
}

func getLocalDigest(image string) (string, error) {
	cmd := exec.Command("docker", "inspect", "--format={{index .RepoDigests 0}}", image)

	var out bytes.Buffer
	var errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(errOut.String()))
	}

	parts := strings.Split(strings.TrimSpace(out.String()), "@")
	if len(parts) < 2 {
		return "", fmt.Errorf("digest not found")
	}

	return parts[1], nil
}

func pullWithRetry(image string) error {
	var lastErr error
	for i := 0; i < 3; i++ {
		cmd := exec.Command("docker", "pull", image)
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out

		if err := cmd.Run(); err == nil {
			return nil
		} else {
			lastErr = fmt.Errorf("docker pull failed: %s", strings.TrimSpace(out.String()))
		}

		if err := dockerLogin(); err == nil {
			continue
		}

		time.Sleep(5 * time.Second)
	}

	if lastErr != nil {
		return lastErr
	}

	return fmt.Errorf("pull failed")
}

func isImageNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	errorMessage := strings.ToLower(err.Error())
	return strings.Contains(errorMessage, "no such object") || strings.Contains(errorMessage, "no such image")
}

func deploy(service Service) error {
	if err := pullWithRetry(service.Image); err != nil {
		return err
	}

	exec.Command("docker", "stop", service.ContainerName).Run()
	exec.Command("docker", "rm", service.ContainerName).Run()

	cmd := exec.Command(
		"docker", "run", "-d",
		"--name", service.ContainerName,
		"-p", service.Port,
		service.Image,
	)

	return cmd.Run()
}

func loadServices() ([]Service, error) {
	file, err := os.ReadFile("services.json")
	if err != nil {
		return nil, err
	}

	var services []Service
	err = json.Unmarshal(file, &services)

	return services, err
}

func main() {
	services, err := loadServices()
	if err != nil {
		fmt.Println(err)
		return
	}

	for {
		for _, service := range services {
			fmt.Println("checking:", service.Name)

			remoteDigest, err := getRemoteDigest(service.Image)
			if err != nil {
				fmt.Println(err)
				continue
			}

			localDigest, err := getLocalDigest(service.Image)
			if err != nil {
				if isImageNotFoundError(err) {
					fmt.Println("deploy:", service.Name)
					if err := deploy(service); err != nil {
						fmt.Println(err)
					}
					continue
				}

				fmt.Println("cannot inspect local image:", err)
				continue
			}

			if remoteDigest != localDigest {
				fmt.Println("deploy:", service.Name)

				if err := deploy(service); err != nil {
					fmt.Println(err)
				}
			}
		}

		time.Sleep(interval)
	}
}
