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
	Name          string `json:"name"`
	Image         string `json:"image"`
	ContainerName string `json:"container_name"`
	Port          string `json:"port"`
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

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker login failed: %s", out.String())
	}

	return nil
}

func getDockerHubToken() (string, error) {
	username := os.Getenv("DOCKER_USERNAME")
	password := os.Getenv("DOCKER_TOKEN")

	payload := fmt.Sprintf(`{"username":"%s","password":"%s"}`, username, password)

	resp, err := http.Post(
		"https://hub.docker.com/v2/users/login/",
		"application/json",
		strings.NewReader(payload),
	)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var result map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&result)

	token, ok := result["token"].(string)
	if !ok {
		return "", fmt.Errorf("token not found")
	}

	return token, nil
}

func getRemoteDigest(image string) (string, error) {
	token, err := getDockerHubToken()
	if err != nil {
		return "", err
	}

	url := "https://hub.docker.com/v2/repositories/webbe3/youme/tags/backend-latest/"

	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "JWT "+token)

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var result map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&result)

	imagesRaw, ok := result["images"]
	if !ok {
		return "", fmt.Errorf("images field not found: %v", result)
	}

	images := imagesRaw.([]interface{})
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

func pullWithRetry(image string) error {
	for i := 0; i < 3; i++ {
		cmd := exec.Command("docker", "pull", image)

		if err := cmd.Run(); err == nil {
			return nil
		}

		if err := dockerLogin(); err != nil {
			return err
		}

		time.Sleep(5 * time.Second)
	}

	return fmt.Errorf("pull failed")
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
				fmt.Println(err)
				continue
			}

			localDigest, err := getLocalDigest(service.Image)
			if err != nil {
				fmt.Println(err)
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
