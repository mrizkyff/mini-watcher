package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

type Service struct {
	Name        string `json:"name"`
	Image       string `json:"image"`
	ComposePath string `json:"compose_path"`
}

const interval = 1 * time.Minute

func dockerLogin() error {
	username := os.Getenv("DOCKER_USERNAME")
	token := os.Getenv("DOCKER_TOKEN")

	cmd := exec.Command("docker", "login", "-u", username, "--password-stdin")
	cmd.Stdin = strings.NewReader(token)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("docker login failed: %s", out.String())
	}

	fmt.Println("docker login success")
	return nil
}

func getRemoteDigest(image string) (string, error) {
	parts := strings.Split(image, "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid image")
	}

	repoTag := strings.Split(parts[1], ":")
	repo := repoTag[0]
	tag := repoTag[1]

	url := fmt.Sprintf("https://registry.hub.docker.com/v2/repositories/%s/%s/tags/%s", parts[0], repo, tag)

	resp, err := http.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", err
	}

	images := result["images"].([]interface{})
	imageInfo := images[0].(map[string]interface{})

	return imageInfo["digest"].(string), nil
}

func getLocalDigest(image string) (string, error) {
	cmd := exec.Command("docker", "inspect", "--format={{index .RepoDigests 0}}", image)

	var out bytes.Buffer
	cmd.Stdout = &out

	if err := cmd.Run(); err != nil {
		return "", err
	}

	parts := strings.Split(strings.TrimSpace(out.String()), "@")
	if len(parts) < 2 {
		return "", fmt.Errorf("digest not found")
	}

	return parts[1], nil
}

func pullWithRetry(composePath string) error {
	for i := 0; i < 3; i++ {
		cmd := exec.Command("docker", "compose", "-f", composePath, "pull")

		if err := cmd.Run(); err == nil {
			return nil
		}

		fmt.Println("pull failed, relogin retry...")
		if err := dockerLogin(); err != nil {
			return err
		}

		time.Sleep(5 * time.Second)
	}

	return fmt.Errorf("pull failed after retry")
}

func deploy(composePath string) error {
	if err := pullWithRetry(composePath); err != nil {
		return err
	}

	cmd := exec.Command("docker", "compose", "-f", composePath, "up", "-d")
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
	if err := dockerLogin(); err != nil {
		fmt.Println(err)
		return
	}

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
				fmt.Println("remote error:", err)
				continue
			}

			localDigest, err := getLocalDigest(service.Image)
			if err != nil {
				fmt.Println("local error:", err)
				continue
			}

			if remoteDigest != localDigest {
				fmt.Println("deploy:", service.Name)

				if err := deploy(service.ComposePath); err != nil {
					fmt.Println("deploy failed:", err)
				}
			}
		}

		time.Sleep(interval)
	}
}
