package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
)

// ─── Salesforce ───────────────────────────────────────────────────────────────

type SalesforceClient struct {
	AccessToken string
	InstanceURL string
	UserID      string
}

func NewSalesforceClient() (*SalesforceClient, error) {
	sfURL := os.Getenv("SF_LOGIN_URL") // e.g. https://login.salesforce.com
	username := os.Getenv("SF_USERNAME")
	password := os.Getenv("SF_PASSWORD")
	securityToken := os.Getenv("SF_SECURITY_TOKEN")
	clientID := os.Getenv("SF_CLIENT_ID")
	clientSecret := os.Getenv("SF_CLIENT_SECRET")

	params := url.Values{}
	params.Set("grant_type", "password")
	params.Set("client_id", clientID)
	params.Set("client_secret", clientSecret)
	params.Set("username", username)
	params.Set("password", password+securityToken)

	resp, err := http.PostForm(sfURL+"/services/oauth2/token", params)
	if err != nil {
		return nil, fmt.Errorf("salesforce auth request failed: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("salesforce auth failed (status %d): %s", resp.StatusCode, string(body))
	}

	var result struct {
		AccessToken string `json:"access_token"`
		InstanceURL string `json:"instance_url"`
		ID          string `json:"id"` // e.g. https://login.salesforce.com/id/OrgID/UserID
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse auth response: %w", err)
	}

	// Extract UserID from identity URL
	parts := strings.Split(result.ID, "/")
	userID := parts[len(parts)-1]

	return &SalesforceClient{
		AccessToken: result.AccessToken,
		InstanceURL: result.InstanceURL,
		UserID:      userID,
	}, nil
}

// GetCurrentAlias fetches the current alias of the authenticated user
func (sf *SalesforceClient) GetCurrentAlias() (string, error) {
	endpoint := fmt.Sprintf("%s/services/data/v59.0/sobjects/User/%s", sf.InstanceURL, sf.UserID)

	req, _ := http.NewRequest("GET", endpoint, nil)
	req.Header.Set("Authorization", "Bearer "+sf.AccessToken)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	var user map[string]interface{}
	if err := json.Unmarshal(body, &user); err != nil {
		return "", err
	}

	alias, ok := user["Alias"].(string)
	if !ok {
		return "", fmt.Errorf("alias field not found in user record")
	}
	return alias, nil
}

// UpdateAlias updates the Alias field for the authenticated user
func (sf *SalesforceClient) UpdateAlias(newAlias string) error {
	endpoint := fmt.Sprintf("%s/services/data/v59.0/sobjects/User/%s", sf.InstanceURL, sf.UserID)

	payload := map[string]string{"Alias": newAlias}
	body, _ := json.Marshal(payload)

	req, _ := http.NewRequest("PATCH", endpoint, bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+sf.AccessToken)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 204 {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("update failed (status %d): %s", resp.StatusCode, string(respBody))
	}
	return nil
}

// ─── OpenAI ──────────────────────────────────────────────────────────────────

type OpenAIClient struct {
	APIKey string
}

type ParsedIntent struct {
	Action   string `json:"action"`   // "update_alias"
	NewAlias string `json:"new_alias"` // extracted value
	Raw      string `json:"raw"`      // original user message
}

func NewOpenAIClient() *OpenAIClient {
	return &OpenAIClient{APIKey: os.Getenv("OPENAI_API_KEY")}
}

func (ai *OpenAIClient) ParseUserIntent(userMessage string) (*ParsedIntent, error) {
	systemPrompt := `You are a Salesforce admin assistant. Your job is to parse user requests and extract intent.

The user wants to modify their Salesforce Personal Information settings.
Currently supported actions:
- update_alias: Change the user's Alias field

You MUST respond with ONLY a valid JSON object, no markdown, no explanation.
JSON format:
{
  "action": "update_alias",
  "new_alias": "<extracted alias value>"
}

Rules for alias extraction:
- Alias must be 1-8 characters
- If the user provides a value like "change alias to xyz" or "set my alias as xyz", extract "xyz"
- If no valid alias is found, set "new_alias" to ""

Examples:
User: "Change my alias to jsmith"  → {"action": "update_alias", "new_alias": "jsmith"}
User: "把我的alias改为testuser"     → {"action": "update_alias", "new_alias": "testuser"}
User: "set alias as MK2024"         → {"action": "update_alias", "new_alias": "MK2024"}`

	requestBody := map[string]interface{}{
		"model": "gpt-4o",
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userMessage},
		},
		"max_tokens":  200,
		"temperature": 0,
	}

	bodyBytes, _ := json.Marshal(requestBody)
	req, _ := http.NewRequest("POST", "https://api.openai.com/v1/chat/completions", bytes.NewBuffer(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+ai.APIKey)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("openai request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("openai error (status %d): %s", resp.StatusCode, string(respBody))
	}

	var openAIResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBody, &openAIResp); err != nil {
		return nil, fmt.Errorf("failed to parse openai response: %w", err)
	}

	content := strings.TrimSpace(openAIResp.Choices[0].Message.Content)
	var intent ParsedIntent
	if err := json.Unmarshal([]byte(content), &intent); err != nil {
		return nil, fmt.Errorf("failed to parse intent JSON from AI: %s", content)
	}
	intent.Raw = userMessage
	return &intent, nil
}

// ─── HTTP Handlers ────────────────────────────────────────────────────────────

type ChatRequest struct {
	Message string `json:"message" binding:"required"`
}

type ChatResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func handleChat(c *gin.Context) {
	var req ChatRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, ChatResponse{Success: false, Message: "请求格式错误: " + err.Error()})
		return
	}

	log.Printf("[Chat] User message: %s", req.Message)

	// Step 1: Parse intent via OpenAI
	aiClient := NewOpenAIClient()
	intent, err := aiClient.ParseUserIntent(req.Message)
	if err != nil {
		c.JSON(500, ChatResponse{Success: false, Message: "AI 解析失败: " + err.Error()})
		return
	}

	log.Printf("[Chat] Parsed intent: action=%s, new_alias=%s", intent.Action, intent.NewAlias)

	if intent.Action != "update_alias" || intent.NewAlias == "" {
		c.JSON(200, ChatResponse{
			Success: false,
			Message: "抱歉，我没能理解您想修改的内容。请尝试：\"把我的 alias 改为 [新值]\"",
		})
		return
	}

	// Validate alias length (Salesforce limit: 8 chars)
	if len(intent.NewAlias) > 8 {
		c.JSON(200, ChatResponse{
			Success: false,
			Message: fmt.Sprintf("Alias 最多 8 个字符，您输入的 \"%s\" 有 %d 个字符，请缩短后再试。", intent.NewAlias, len(intent.NewAlias)),
		})
		return
	}

	// Step 2: Authenticate with Salesforce
	sfClient, err := NewSalesforceClient()
	if err != nil {
		c.JSON(500, ChatResponse{Success: false, Message: "Salesforce 认证失败: " + err.Error()})
		return
	}

	// Step 3: Get current alias
	currentAlias, err := sfClient.GetCurrentAlias()
	if err != nil {
		log.Printf("[Chat] Failed to get current alias: %v", err)
		currentAlias = "unknown"
	}

	// Step 4: Update alias
	if err := sfClient.UpdateAlias(intent.NewAlias); err != nil {
		c.JSON(500, ChatResponse{
			Success: false,
			Message: "Salesforce 更新失败: " + err.Error(),
		})
		return
	}

	log.Printf("[Chat] Alias updated: %s → %s", currentAlias, intent.NewAlias)

	c.JSON(200, ChatResponse{
		Success: true,
		Message: fmt.Sprintf("✅ 修改成功！您的 Alias 已从 \"%s\" 更新为 \"%s\"。", currentAlias, intent.NewAlias),
		Data: map[string]string{
			"old_alias": currentAlias,
			"new_alias": intent.NewAlias,
		},
	})
}

func handleHealth(c *gin.Context) {
	c.JSON(200, gin.H{"status": "ok", "service": "sf-chatbot-backend"})
}

// ─── Main ─────────────────────────────────────────────────────────────────────

func main() {
	// Load .env file if present
	if err := godotenv.Load(); err != nil {
		log.Println("No .env file found, using environment variables")
	}

	// Validate required env vars
	required := []string{"SF_LOGIN_URL", "SF_USERNAME", "SF_PASSWORD", "SF_CLIENT_ID", "SF_CLIENT_SECRET", "OPENAI_API_KEY"}
	for _, key := range required {
		if os.Getenv(key) == "" {
			log.Fatalf("Missing required env var: %s", key)
		}
	}

	r := gin.Default()

	// CORS — allow Chrome extension and local dev
	r.Use(cors.New(cors.Config{
		AllowOrigins:     []string{"*"},
		AllowMethods:     []string{"GET", "POST", "OPTIONS"},
		AllowHeaders:     []string{"Content-Type", "Authorization"},
		AllowCredentials: false,
	}))

	r.GET("/health", handleHealth)
	r.POST("/chat", handleChat)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("🚀 Server running on http://localhost:%s", port)
	r.Run(":" + port)
}
