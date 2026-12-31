package main

import (
	"context"
	"crypto/rand"
	"dagger/homerun-library/internal/dagger"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"
)

type HomerunLibrary struct{}

// TestResult represents the result of a single test
type TestResult struct {
	TestPath string  `json:"test_path"`
	Status   string  `json:"status"` // "passed" or "failed"
	Duration float64 `json:"duration_seconds"`
	Error    string  `json:"error,omitempty"`
}

// TestReport represents the full test report
type TestReport struct {
	TotalTests    int          `json:"total_tests"`
	PassedTests   int          `json:"passed_tests"`
	FailedTests   int          `json:"failed_tests"`
	TotalDuration float64      `json:"total_duration_seconds"`
	Timestamp     string       `json:"timestamp"`
	Results       []TestResult `json:"results"`
}

// testCase is one entry of the Redis-backed test suite. Cmd is executed in the
// test container with a redis-stack service bound.
type testCase struct {
	Name string
	Cmd  []string
}

// redisTests are run by RunAllTests and RunAllTestsWithReport. The demo
// programs under tests/ exercise the public API end to end; the tagged Go test
// suite covers the cases that need a real RedisJSON server.
var redisTests = []testCase{
	{Name: "tests/helpers/pick_random.go", Cmd: []string{"go", "run", "tests/helpers/pick_random.go"}},
	{Name: "tests/pitcher/pitch_message.go", Cmd: []string{"go", "run", "tests/pitcher/pitch_message.go"}},
	{Name: "tests/table/print_demo.go", Cmd: []string{"go", "run", "tests/table/print_demo.go"}},
	{Name: "go test -tags=integration ./...", Cmd: []string{"go", "test", "-tags=integration", "-v", "./..."}},
}

func (m *HomerunLibrary) RunAllTests(
	ctx context.Context,
	source *dagger.Directory,
	// +optional
	// +default="1.26.11"
	goVersion string,
) bool {
	report := TestReport{
		TotalTests: len(redisTests),
		Timestamp:  time.Now().Format(time.RFC3339),
		Results:    make([]TestResult, 0, len(redisTests)),
	}

	allOK := true
	startTime := time.Now()

	for _, tc := range redisTests {
		t := tc.Name
		testStart := time.Now()
		_, err := m.runWithRedis(ctx, source, goVersion, tc.Cmd)
		duration := time.Since(testStart).Seconds()

		result := TestResult{
			TestPath: t,
			Duration: duration,
		}

		if err != nil {
			fmt.Printf("❌ Test failed: %s (%v) [%.2fs]\n", t, err, duration)
			result.Status = "failed"
			result.Error = err.Error()
			report.FailedTests++
			allOK = false
		} else {
			fmt.Printf("✅ Test passed: %s [%.2fs]\n", t, duration)
			result.Status = "passed"
			report.PassedTests++
		}

		report.Results = append(report.Results, result)
	}

	report.TotalDuration = time.Since(startTime).Seconds()

	// Generate and print the report
	reportJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Printf("⚠️  Failed to generate report: %v\n", err)
	} else {
		fmt.Printf("\n=== Test Report ===\n%s\n", string(reportJSON))
	}

	return allOK
}

// RunAllTestsWithReport runs all tests and exports the test report as a file.
//
// The report is always produced, so the CI artifact survives a failing run.
// Unless failOnError is disabled, the call itself also returns an error when a
// test failed — without that, a red suite still exits 0 and the pipeline goes
// green (see issue #95).
func (m *HomerunLibrary) RunAllTestsWithReport(
	ctx context.Context,
	source *dagger.Directory,
	// +optional
	// +default="1.26.11"
	goVersion string,
	// +optional
	// +default=true
	failOnError bool,
) (*dagger.File, error) {
	report := TestReport{
		TotalTests: len(redisTests),
		Timestamp:  time.Now().Format(time.RFC3339),
		Results:    make([]TestResult, 0, len(redisTests)),
	}

	startTime := time.Now()

	for _, tc := range redisTests {
		t := tc.Name
		testStart := time.Now()
		_, err := m.runWithRedis(ctx, source, goVersion, tc.Cmd)
		duration := time.Since(testStart).Seconds()

		result := TestResult{
			TestPath: t,
			Duration: duration,
		}

		if err != nil {
			fmt.Printf("❌ Test failed: %s (%v) [%.2fs]\n", t, err, duration)
			result.Status = "failed"
			result.Error = err.Error()
			report.FailedTests++
		} else {
			fmt.Printf("✅ Test passed: %s [%.2fs]\n", t, duration)
			result.Status = "passed"
			report.PassedTests++
		}

		report.Results = append(report.Results, result)
	}

	report.TotalDuration = time.Since(startTime).Seconds()

	// Generate JSON report
	reportJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Printf("⚠️  Failed to generate report: %v\n", err)
		reportJSON = []byte(fmt.Sprintf(`{"error": "Failed to generate report: %v"}`, err))
	}

	fmt.Printf("\n=== Test Report ===\n%s\n", string(reportJSON))

	// Return the report as a Dagger file
	reportFile := dag.Directory().
		WithNewFile("test-report.json", string(reportJSON)).
		File("test-report.json")

	if failOnError && report.FailedTests > 0 {
		return reportFile, fmt.Errorf("%d of %d tests failed", report.FailedTests, report.TotalTests)
	}

	return reportFile, nil
}

// helper: generate a random password
func randomPassword(length int) (string, error) {
	b := make([]byte, length)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (m *HomerunLibrary) RunTestWithRedis(
	ctx context.Context,
	source *dagger.Directory,
	// +optional
	// +default="1.26.11"
	goVersion string,
	testPath string,
) (string, error) {
	return m.runWithRedis(ctx, source, goVersion, []string{"go", "run", testPath})
}

// runWithRedis executes cmd in a Go container with a redis-stack service bound
// as "redis". Connection details are exported as REDIS_* environment variables.
func (m *HomerunLibrary) runWithRedis(
	ctx context.Context,
	source *dagger.Directory,
	goVersion string,
	cmd []string,
) (string, error) {
	// generate random redis password
	generatedRedisPassword, err := randomPassword(16)
	if err != nil {
		return "", fmt.Errorf("failed to generate redis password: %w", err)
	}

	// START REDIS SERVICE IN BACKGROUND
	redis := dag.Container().
		From("redis/redis-stack-server:7.2.0-v18").
		WithEnvVariable("REDIS_ARGS", "--requirepass "+generatedRedisPassword).
		WithExposedPort(6379).
		AsService()

	// RUN TEST CONTAINER
	return dag.Container().
		From("golang:"+goVersion+"-alpine").
		WithMountedDirectory("/src", source).
		WithWorkdir("/src").
		WithMountedCache("/go/pkg/mod", dag.CacheVolume("gomod")).
		WithMountedCache("/root/.cache/go-build", dag.CacheVolume("gobuild")).
		WithServiceBinding("redis", redis).
		WithEnvVariable("REDIS_ADDR", "redis").
		WithEnvVariable("REDIS_PORT", "6379").
		WithEnvVariable("REDIS_STREAM", "messages").
		WithEnvVariable("REDIS_PASSWORD", generatedRedisPassword).
		WithExec([]string{"go", "mod", "download"}).
		WithExec(cmd).
		Stdout(ctx)
}
