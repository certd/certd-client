package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/certd/certd-client/internal/app_provider"
	"github.com/certd/certd-client/internal/app_provider/apache"
	"github.com/certd/certd-client/internal/app_provider/nginx"
	"github.com/certd/certd-client/internal/logging"
	"github.com/certd/certd-client/internal/schedule"
	"github.com/certd/certd-client/internal/store"
	storeRepo "github.com/certd/certd-client/internal/store/repo"
	"github.com/certd/certd-client/internal/syncservice"
	"github.com/certd/certd-client/internal/updater"
	"github.com/certd/certd-client/internal/version"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type testTUILogger struct {
	output *bytes.Buffer
	sink   func(string)
}

func (l *testTUILogger) write(level, format string, args ...any) {
	message := "[" + level + "] " + fmt.Sprintf(format, args...)
	if l.output != nil {
		_, _ = fmt.Fprintln(l.output, message)
	}
	if l.sink != nil {
		l.sink(message)
	}
}

func (l *testTUILogger) Info(format string, args ...any)    { l.write("INFO", format, args...) }
func (l *testTUILogger) Warning(format string, args ...any) { l.write("WARNING", format, args...) }
func (l *testTUILogger) Error(format string, args ...any)   { l.write("ERROR", format, args...) }

func testRegistry() *app_provider.Registry {
	return app_provider.NewRegistry(nginx.New(), apache.New())
}

type staticProvider struct {
	typeName string
	apps     []app_provider.App
}

func (p staticProvider) Type() string { return p.typeName }

func (p staticProvider) ScanApps(_ string, report func(app_provider.Progress)) ([]app_provider.App, error) {
	if report != nil {
		report(app_provider.Progress{ProviderType: p.typeName, ScannedDirectories: 1})
	}
	return p.apps, nil
}

func (p staticProvider) ScanSites(app_provider.App) ([]app_provider.Site, error) { return nil, nil }

func TestAppendDisplayLogAddsDisplayTime(t *testing.T) {
	model := Model{}
	model.appendDisplayLog("扫描完成")

	if len(model.logs) != 1 {
		t.Fatalf("expected one log entry, got %d", len(model.logs))
	}
	if !regexp.MustCompile(`^\d{2}:\d{2}:\d{2} 扫描完成$`).MatchString(model.logs[0]) {
		t.Fatalf("expected a time-prefixed log entry, got %q", model.logs[0])
	}
}

func TestUpdateAddsExternalLogMessage(t *testing.T) {
	model := NewModel(nil, nil, nil, nil)
	updated, _ := model.Update(LogMessage("证书同步失败：应用[iis] 部署失败\n    + CategoryInfo : OperationStopped\n    + FullyQualifiedErrorId : ValueDoesNotFallWithinTheExpectedRange"))
	got := updated.(Model).logs
	if len(got) != 1 || !strings.Contains(got[0], "证书同步失败") {
		t.Fatalf("external log should appear in TUI log panel, got %#v", got)
	}
	if strings.Contains(got[0], "CategoryInfo") || strings.Contains(got[0], "FullyQualifiedErrorId") {
		t.Fatalf("external full command detail must not enter TUI layout, got %q", got[0])
	}
}

func TestVersionCheckLogsChannelsAndUpdate(t *testing.T) {
	var output bytes.Buffer
	latestVersion := version.String() + "-test"
	model := Model{logger: &testTUILogger{output: &output}}
	updated, _ := model.Update(updateCheckedMsg{result: &updater.Result{
		Version:  latestVersion,
		Channels: []updater.Channel{{Name: "AtomGit", Version: latestVersion, Latency: 120 * time.Millisecond}, {Name: "GitHub", Version: latestVersion, Latency: 250 * time.Millisecond}},
		Fastest:  updater.Channel{Name: "AtomGit"},
	}})
	model = updated.(Model)
	if !strings.Contains(output.String(), "版本检查结果：AtomGit") || !strings.Contains(output.String(), "发现新版本") {
		t.Fatalf("expected version check logs, got %q", output.String())
	}
	if model.updateResult == nil || model.updateResult.Version != latestVersion {
		t.Fatalf("expected update result to be stored, got %#v", model.updateResult)
	}
	if model.status != "发现新版本 v"+latestVersion {
		t.Fatalf("expected new-version status, got %q", model.status)
	}
}

func TestTitleUpdateNoticeIsStaticWithoutChangingMenu(t *testing.T) {
	shown := renderTitleWithUpdate(120, "0.4.0")
	hidden := renderTitleWithUpdate(120, "0.4.0")
	if !strings.Contains(shown, "有更新 v0.4.0") {
		t.Fatalf("expected title update notice, got %q", shown)
	}
	if hidden != shown {
		t.Fatalf("expected update notice to remain static, shown=%q hidden=%q", shown, hidden)
	}
	model := Model{menuCursor: updateMenuIndex, updateResult: &updater.Result{Version: "0.4.0"}, width: 120}
	if !strings.Contains(model.View(), "更新版本") {
		t.Fatal("expected update menu item to remain visible")
	}
}

func TestAppendLogKeepsCommandDetailInLogFileOnly(t *testing.T) {
	var logFile bytes.Buffer
	logger := &testTUILogger{output: &logFile}
	model := Model{logger: logger}
	logger.sink = model.appendDisplayLog
	detail := "证书同步失败：应用[iis] 站点[251] aaa.handfree.work 部署失败：值不在预期的范围内。\n" +
		"    + CategoryInfo          : OperationStopped: (:), ArgumentException\n" +
		"    + FullyQualifiedErrorId : ValueDoesNotFallWithinTheExpectedRange,Microsoft.PowerShell.Commands.InvokeMethodCommand\n"

	model.logInfo(detail)

	if len(model.logs) != 1 {
		t.Fatalf("expected one log entry, got %d", len(model.logs))
	}
	if !strings.Contains(model.logs[0], "值不在预期的范围内") {
		t.Fatalf("expected brief error in TUI log, got %q", model.logs[0])
	}
	if strings.Contains(model.logs[0], "CategoryInfo") || strings.Contains(model.logs[0], "FullyQualifiedErrorId") {
		t.Fatalf("expected TUI log to hide PowerShell detail, got %q", model.logs[0])
	}
	if !strings.Contains(logFile.String(), "CategoryInfo") || !strings.Contains(logFile.String(), "FullyQualifiedErrorId") {
		t.Fatalf("expected full error detail in log file, got %q", logFile.String())
	}
}

func TestAppendLogTruncatesLongBriefErrorInTui(t *testing.T) {
	var logFile bytes.Buffer
	logger := &testTUILogger{output: &logFile}
	model := Model{logger: logger}
	logger.sink = model.appendDisplayLog
	fullText := strings.Repeat("证书同步失败：读取配置文件详细错误 ", 40)

	model.logInfo(fullText)

	if !strings.HasSuffix(model.logs[0], "…（详见日志文件）") {
		t.Fatalf("expected truncated TUI log entry, got %q", model.logs[0])
	}
	if utf8.RuneCountInString(model.logs[0]) > logBriefMessageRunes+20 {
		t.Fatalf("expected short TUI log entry, got %d runes", utf8.RuneCountInString(model.logs[0]))
	}
	if !strings.Contains(logFile.String(), fullText) {
		t.Fatalf("expected untruncated log file entry, got %q", logFile.String())
	}
}

func TestLogPagingMovesByOnePageAndReturnsToBottom(t *testing.T) {
	model := Model{}
	for i := 1; i <= 25; i++ {
		model.logs = append(model.logs, fmt.Sprintf("log-%02d", i))
	}

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	model = updated.(Model)
	if model.logScroll != logPageSize {
		t.Fatalf("expected page up to move by %d, got %d", logPageSize, model.logScroll)
	}
	if !strings.Contains(model.View(), "log-07") || strings.Contains(model.View(), "log-25") {
		t.Fatal("page up should show an older log page")
	}

	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	model = updated.(Model)
	if model.logScroll != 0 {
		t.Fatalf("expected page down to return to bottom, got %d", model.logScroll)
	}
	if !strings.Contains(model.View(), "log-25") {
		t.Fatal("page down should show the latest log page")
	}
}

func TestExecutionLogShowsPagingHintAndScrollbarPosition(t *testing.T) {
	model := Model{width: 120}
	for i := 0; i < 25; i++ {
		model.logs = append(model.logs, fmt.Sprintf("log-%02d", i))
	}
	view := model.View()
	for _, expected := range []string{"PageUp/PageDown 翻页", "滚动位置", "1/3"} {
		if !strings.Contains(view, expected) {
			t.Fatalf("expected %q in execution log view:\n%s", expected, view)
		}
	}
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "执行日志（") && (!strings.Contains(line, "滚动位置") || !strings.Contains(line, "1/3")) {
			t.Fatalf("scrollbar header wrapped onto another line: %q", line)
		}
	}
}

func TestScanProgressTickWritesProgressLog(t *testing.T) {
	progress := make(chan app_provider.Progress, 1)
	progress <- app_provider.Progress{ScannedDirectories: 42, RemainingDirectories: 7}
	model := Model{scanning: true, scanProgressCh: progress}
	var output bytes.Buffer
	logger := &testTUILogger{output: &output}
	logger.sink = model.appendDisplayLog
	model.logger = logger

	updated, next := model.Update(scanProgressTickMsg{})
	model = updated.(Model)
	if next == nil {
		t.Fatal("expected the next progress tick to be scheduled")
	}
	if !strings.Contains(model.status, "已扫描 42 个目录，剩余 7 个目录") {
		t.Fatalf("unexpected progress status: %q", model.status)
	}
	if !strings.Contains(output.String(), "已扫描 42 个目录，剩余 7 个目录") {
		t.Fatalf("expected progress log, got %q", output.String())
	}
}

func TestStartingScanWritesLogImmediately(t *testing.T) {
	var output bytes.Buffer
	logger := &testTUILogger{output: &output}
	model := NewModel(nil, nil, logger, testRegistry())
	logger.sink = model.appendDisplayLog
	model.rootInput.SetValue("C:\\scan-root")

	updated, command := model.updateRootInput(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil || !model.scanning {
		t.Fatal("expected scanning command to start")
	}
	if !strings.Contains(output.String(), "开始扫描根目录：C:\\scan-root") {
		t.Fatalf("expected immediate scan log, got %q", output.String())
	}
}

func TestStartingAppScanDisablesMissingApplications(t *testing.T) {
	db, err := store.OpenDatabase("file:disable-before-scan?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	repo := storeRepo.NewTargetAppRepository(db)
	missingRoot := filepath.Join(t.TempDir(), "missing")
	if err := repo.Add([]storeRepo.TargetApp{{RootDir: missingRoot, AppType: "nginx"}}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	logger := &testTUILogger{output: &output}
	model := NewModel(repo, nil, logger, testRegistry())
	logger.sink = model.appendDisplayLog
	model.rootInput.SetValue(t.TempDir())

	updated, command := model.updateRootInput(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil || !model.scanning || !strings.Contains(output.String(), "已禁用 1 个不存在的应用目录") {
		t.Fatalf("expected disabled-app precheck before scan, got %q", output.String())
	}
	apps, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}
	if apps[0].Enabled {
		t.Fatalf("expected missing application to be disabled, got %#v", apps[0])
	}
}

func TestMenuIncludesSiteScan(t *testing.T) {
	if len(menuItems) != 7 || menuItems[1] != "站点扫描" || menuItems[3] != "Certd接口设置" || menuItems[4] != "同步证书" || menuItems[5] != "定时执行" || menuItems[openLogMenuIndex] != "打开日志" {
		t.Fatalf("expected full menu items, got %#v", menuItems)
	}
	if !strings.Contains(menuHelp(scheduledSyncMenuIndex), "启动") {
		t.Fatalf("expected scheduled execution help, got %q", menuHelp(scheduledSyncMenuIndex))
	}
	if scheduledActionItems[4] != "服务管理" || !strings.Contains(scheduledActionHelp(4), "系统服务") {
		t.Fatalf("expected service management under scheduled execution with help, items=%#v help=%q", scheduledActionItems, scheduledActionHelp(4))
	}
}

func TestMenuIncludesOpenLogFile(t *testing.T) {
	if menuItems[openLogMenuIndex] != "打开日志" {
		t.Fatalf("expected open log menu item, got %#v", menuItems)
	}
	if !strings.Contains(menuHelp(openLogMenuIndex), "日志") || !strings.Contains(menuHelp(openLogMenuIndex), "client.log") {
		t.Fatalf("expected open log help, got %q", menuHelp(openLogMenuIndex))
	}
}

func TestOpenLogMenuOpensLogFile(t *testing.T) {
	var output bytes.Buffer
	opened := ""
	model := Model{menuCursor: openLogMenuIndex, logger: &testTUILogger{output: &output}, openLog: func(path string) error {
		opened = path
		return nil
	}}

	updated, command := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil {
		t.Fatal("expected open log command")
	}
	if model.StartRequested() {
		t.Fatal("expected open log menu to keep the TUI running")
	}
	message := command()
	openedMessage, ok := message.(logOpenedMsg)
	if !ok {
		t.Fatalf("expected log opened message, got %#v", message)
	}
	if openedMessage.err != nil || opened != logging.DefaultPath() {
		t.Fatalf("unexpected opened log file: path=%q err=%v", opened, openedMessage.err)
	}

	updated, _ = model.Update(openedMessage)
	model = updated.(Model)
	if !strings.Contains(model.status, "已打开日志文件") || !strings.Contains(model.status, logging.DefaultPath()) {
		t.Fatalf("expected open log status, got %q", model.status)
	}
	if !strings.Contains(output.String(), logging.DefaultPath()) {
		t.Fatalf("expected open log entry in logger, got %q", output.String())
	}
}

func TestOpenLogMenuReportsFailure(t *testing.T) {
	var output bytes.Buffer
	model := Model{menuCursor: openLogMenuIndex, logger: &testTUILogger{output: &output}, openLog: func(string) error {
		return errors.New("拒绝访问")
	}}

	updated, command := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil {
		t.Fatal("expected open log command")
	}

	updated, _ = model.Update(command())
	model = updated.(Model)
	if !strings.Contains(model.status, "打开日志文件失败") || !strings.Contains(model.status, "拒绝访问") {
		t.Fatalf("expected open log failure status, got %q", model.status)
	}
	if !strings.Contains(output.String(), "拒绝访问") {
		t.Fatalf("expected open log failure entry in logger, got %q", output.String())
	}
}

// 同步或扫描进行中最需要查看日志，打开日志不能受“已有任务正在执行”限制。
func TestOpenLogMenuStaysAvailableWhileTaskRunning(t *testing.T) {
	model := Model{menuCursor: openLogMenuIndex, syncing: true, openLog: func(string) error { return nil }}

	updated, command := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil {
		t.Fatal("expected open log command while synchronizing")
	}
	if model.status == "已有任务正在执行" {
		t.Fatalf("expected open log to bypass running task guard, got %q", model.status)
	}
}

func TestScheduledSyncMenuAsksForServiceConfirmation(t *testing.T) {
	model := NewModelWithSettings(nil, nil, nil, nil, testRegistry())
	model.menuCursor = scheduledSyncMenuIndex

	updated, command := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)

	if model.screen != scheduledActionsScreen || len(scheduledActionItems) != 5 || scheduledActionItems[0] != "启动定时同步服务" || scheduledActionItems[1] != "定时设置" || scheduledActionItems[2] != "停止服务" || scheduledActionItems[3] != "卸载服务" || scheduledActionItems[4] != "服务管理" {
		t.Fatalf("expected five scheduled execution actions, screen=%v items=%#v", model.screen, scheduledActionItems)
	}
	if model.StartRequested() {
		t.Fatal("定时同步应先弹出确认，不应直接切换 start 模式")
	}
	if command != nil {
		t.Fatal("确认前不应执行任何命令")
	}
}

func TestScheduledSyncConfirmStartsServiceAndFollowsLogs(t *testing.T) {
	var output bytes.Buffer
	called := false
	model := Model{screen: serviceConfirmScreen, logger: &testTUILogger{output: &output}, startService: func() error {
		called = true
		return nil
	}}
	updated, command := model.updateServiceConfirm(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil {
		t.Fatal("确认后应返回启动服务命令")
	}
	if _, ok := command().(serviceActionResultMsg); !ok {
		t.Fatalf("expected serviceActionResultMsg, got %#v", command())
	}
	if !called {
		t.Fatal("expected injected service starter to be called")
	}
	updated, command = model.Update(serviceActionResultMsg{action: "ensure"})
	model = updated.(Model)
	if command == nil {
		t.Fatal("服务启动成功后应返回日志跟踪命令并退出 TUI")
	}
	if model.screen != serviceConfirmScreen {
		t.Fatalf("服务启动成功后不应继续显示 TUI，got screen %v", model.screen)
	}
	if !strings.Contains(model.status, "服务已启动") || !strings.Contains(model.status, "Ctrl+C") {
		t.Fatalf("应提示服务已启动并说明退出方式，got %q", model.status)
	}
	if !strings.Contains(output.String(), "Ctrl+C") {
		t.Fatalf("启动成功提示应写入日志，got %q", output.String())
	}
}

func TestScheduledSyncConfirmCancelReturnsHome(t *testing.T) {
	model := Model{screen: serviceConfirmScreen}
	updated, command := model.updateServiceConfirm(tea.KeyMsg{Type: tea.KeyEscape})
	model = updated.(Model)
	if model.screen != homeScreen {
		t.Fatalf("expected esc to return home, got %v", model.screen)
	}
	if command != nil {
		t.Fatal("取消不应执行命令")
	}
}

func TestScheduledSyncFailureKeepsTUIOpen(t *testing.T) {
	model := NewModelWithSettings(nil, nil, nil, nil, testRegistry())
	updated, command := model.Update(serviceActionResultMsg{action: "ensure", err: errors.New("需要管理员权限")})
	model = updated.(Model)
	if command != nil {
		t.Fatal("服务启动失败不应退出 TUI")
	}
	if !strings.Contains(model.status, "需要管理员权限") {
		t.Fatalf("expected failure reason shown, got %q", model.status)
	}
}

func TestScheduledSyncFailureIsNeverReportedAsSuccess(t *testing.T) {
	var output bytes.Buffer
	model := Model{logger: &testTUILogger{output: &output}}
	updated, command := model.Update(serviceActionResultMsg{action: "ensure", err: errors.New("注册服务失败: access denied")})
	model = updated.(Model)
	if command != nil || !strings.Contains(model.status, "失败") || !strings.Contains(model.status, "access denied") {
		t.Fatalf("expected startup failure and reason, status=%q command=%v", model.status, command)
	}
	if strings.Contains(model.status, "服务已启动") || !strings.Contains(output.String(), "access denied") {
		t.Fatalf("failure must not be logged as success and must retain its cause, status=%q log=%q", model.status, output.String())
	}
}

func TestScheduledSyncConfirmElevatesViaSudoWhenNeeded(t *testing.T) {
	var output bytes.Buffer
	elevateCalled := false
	starterCalled := false
	model := Model{screen: serviceConfirmScreen, logger: &testTUILogger{output: &output},
		serviceElevator: func() (*exec.Cmd, error) {
			elevateCalled = true
			return exec.Command("echo", "placeholder-not-run"), nil
		},
		startService: func() error {
			starterCalled = true
			return nil
		}}
	updated, command := model.updateServiceConfirm(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if !elevateCalled {
		t.Fatal("expected service elevator to be consulted")
	}
	if starterCalled {
		t.Fatal("提权路径不应直接调用普通启动器")
	}
	if command == nil {
		t.Fatal("需要提权时应返回 tea.ExecProcess 命令")
	}
	if !strings.Contains(model.status, "sudo") {
		t.Fatalf("提权提示应包含 sudo，got %q", model.status)
	}
}

func TestScheduledSyncConfirmElevationPrepFailureShowsError(t *testing.T) {
	var output bytes.Buffer
	model := Model{screen: serviceConfirmScreen, logger: &testTUILogger{output: &output},
		serviceElevator: func() (*exec.Cmd, error) {
			return nil, errors.New("保存定时设置失败")
		}}
	updated, command := model.updateServiceConfirm(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command != nil {
		t.Fatal("提权准备失败不应执行命令")
	}
	if model.screen != serviceConfirmScreen {
		t.Fatalf("提权准备失败应留在确认界面，got %v", model.screen)
	}
	if !strings.Contains(model.status, "保存定时设置失败") {
		t.Fatalf("应显示准备失败原因，got %q", model.status)
	}
}

func TestScheduledSyncConfirmNoElevationFallsBackToStarter(t *testing.T) {
	var output bytes.Buffer
	starterCalled := false
	model := Model{screen: serviceConfirmScreen, logger: &testTUILogger{output: &output},
		serviceElevator: func() (*exec.Cmd, error) { return nil, nil },
		startService: func() error {
			starterCalled = true
			return nil
		}}
	updated, command := model.updateServiceConfirm(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if command == nil {
		t.Fatal("无需提权时应返回普通启动命令")
	}
	if _, ok := command().(serviceActionResultMsg); !ok {
		t.Fatalf("expected serviceActionResultMsg, got %#v", command())
	}
	if !starterCalled {
		t.Fatal("expected injected service starter to be called")
	}
}

func TestViewShowsSelectedMenuHelpWithSquareBorder(t *testing.T) {
	model := NewModel(nil, nil, nil, nil)
	model.width = 100
	model.menuCursor = 4

	view := model.View()

	if !strings.Contains(view, menuHelp(model.menuCursor)) {
		t.Fatalf("expected selected menu help in view: %s", view)
	}
	if strings.Contains(view, "▶") || !strings.Contains(view, "> 同步证书") {
		t.Fatalf("expected a single-column menu cursor: %s", view)
	}
	if strings.Contains(view, "╭") || strings.Contains(view, "╮") {
		t.Fatalf("expected menu without rounded border: %s", view)
	}
}

func TestScheduledSubmenuMovesHelpWithSelection(t *testing.T) {
	model := Model{screen: scheduledActionsScreen, selectCursor: 2, width: 100}
	view := model.View()
	if !strings.Contains(view, scheduledActionHelp(2)) || strings.Contains(view, menuHelp(scheduledSyncMenuIndex)) {
		t.Fatalf("expected selected submenu help in view, got:\n%s", view)
	}
	updated, _ := model.updateScheduledActions(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(Model)
	if model.selectCursor != 3 {
		t.Fatalf("expected submenu selection to advance, got %d", model.selectCursor)
	}
	if !strings.Contains(model.View(), scheduledActionHelp(3)) {
		t.Fatalf("expected help to follow submenu selection, got:\n%s", model.View())
	}
}

func TestEscCancelsRunningCertificateSync(t *testing.T) {
	canceled := false
	model := Model{
		syncing:    true,
		syncCancel: func() { canceled = true },
	}

	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEsc})
	model = updated.(Model)

	if !canceled || command != nil || model.status != "正在取消证书同步" {
		t.Fatalf("expected Esc to cancel synchronization, canceled=%v status=%q command=%v", canceled, model.status, command)
	}
}

func TestApplicationScanUsesAllRegisteredProviders(t *testing.T) {
	registry := app_provider.NewRegistry(
		staticProvider{typeName: "nginx", apps: []app_provider.App{{RootDir: "C:\\nginx", AppType: "nginx"}}},
		staticProvider{typeName: "apache", apps: []app_provider.App{{RootDir: "C:\\apache", AppType: "apache"}}},
	)
	model := NewModel(nil, nil, nil, registry)
	message := model.scanApps("C:\\", make(chan app_provider.Progress, 1))()
	completed := message.(scanCompletedMsg)
	if completed.err != nil || len(completed.apps) != 2 {
		t.Fatalf("expected applications from every provider, got %#v", completed)
	}
}

func TestApplicationSelectionViewShowsTypeBeforeInstallPath(t *testing.T) {
	model := Model{
		screen: selectionScreen,
		width:  120,
		discovered: []app_provider.App{
			{AppType: "nginx", RootDir: "C:\\nginx"},
			{AppType: "apache", RootDir: "C:\\Apache24"},
			{AppType: "iis", RootDir: "C:\\Windows\\System32\\inetsrv"},
		},
		selected: make(map[string]bool),
	}

	view := model.View()
	for _, expected := range []string{"[nginx] C:\\nginx", "[apache] C:\\Apache24", "[iis] C:\\Windows\\System32\\inetsrv"} {
		if !strings.Contains(view, expected) {
			t.Fatalf("expected application type before path %q:\n%s", expected, view)
		}
	}
}

func TestRegisteredAppsViewShowsHeadersAndSiteCounts(t *testing.T) {
	model := Model{apps: []storeRepo.TargetApp{{ID: 42, AppType: "nginx", RootDir: "C:\\nginx", Enabled: true, SiteCount: 2, HttpsSiteCount: 1}}}
	view := model.View()
	if !strings.Contains(view, "证书管理工具客户端") {
		t.Fatalf("expected branded title in view:\n%s", view)
	}
	for _, text := range []string{"v" + version.Version, "已登记应用【HTTPS站点数：1，异常：0】", "ID", "类型", "安装目录", "站点数", "HTTPS站点数", "nginx", "42", "C:\\nginx", "2", "1"} {
		if !strings.Contains(view, text) {
			t.Fatalf("expected %q in registered apps view:\n%s", text, view)
		}
	}
	if strings.Contains(view, "0001-01-01") {
		t.Fatalf("registered apps view should not render add time:\n%s", view)
	}
}

func TestRenderTitleUsesCenteredSingleLineWithoutFillingViewport(t *testing.T) {
	title := renderTitle(80)
	lines := strings.Split(title, "\n")
	if len(lines) != 1 {
		t.Fatalf("expected a single-line title, got %q", title)
	}
	for _, expected := range []string{"Certd Client", "证书管理工具客户端", "v" + version.Version} {
		if !strings.Contains(lines[0], expected) {
			t.Fatalf("expected title line %q in %q", expected, lines[0])
		}
	}
	content := strings.TrimLeft(title, " ")
	padding := lipgloss.Width(title) - lipgloss.Width(content)
	wantPadding := (79 - lipgloss.Width(content)) / 2
	if padding != wantPadding || lipgloss.Width(title) >= 80 {
		t.Fatalf("expected centered title without filling the viewport: title=%q padding=%d want=%d", title, padding, wantPadding)
	}
}

func TestViewPlacesMenuDirectlyBelowCenteredTitle(t *testing.T) {
	lines := strings.Split((Model{width: 80}).View(), "\n")
	preview := lines
	if len(preview) > 3 {
		preview = preview[:3]
	}
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "" || !strings.Contains(lines[1], "Certd Client") || strings.TrimSpace(lines[2]) == "" {
		t.Fatalf("expected one blank line above the centered title and the menu directly below it, got %q", preview)
	}
}

func TestViewLeavesLastTerminalColumnUnused(t *testing.T) {
	model := Model{width: 120, menuCursor: 4}

	for _, line := range strings.Split(model.View(), "\n") {
		if lipgloss.Width(line) >= model.width {
			t.Fatalf("rendered line must leave the last terminal column unused: width=%d viewport=%d line=%q", lipgloss.Width(line), model.width, line)
		}
	}
}

func TestRegisteredApplicationsTitleShowsSyncStatus(t *testing.T) {
	title := registeredApplicationsTitle([]storeRepo.TargetApp{{HttpsSiteCount: 3, SyncedSiteCount: 3}})
	if strings.Contains(title, "✓") || strings.Contains(title, "!") {
		t.Fatalf("summary title should not contain an application status icon, got %q", title)
	}

	healthy := formatApplicationRow(storeRepo.TargetApp{HttpsSiteCount: 3, SyncedSiteCount: 3}, 20)
	if !strings.Contains(healthy, "✓") {
		t.Fatalf("expected a check after the application's failure count, got %q", healthy)
	}

	failed := formatApplicationRow(storeRepo.TargetApp{HttpsSiteCount: 3, SyncedSiteCount: 2, FailedSiteCount: 1}, 20)
	if !strings.Contains(failed, "!") {
		t.Fatalf("expected a warning icon after the application's failure count, got %q", failed)
	}
}

func TestApplicationTableSeparatesHeaderFromRows(t *testing.T) {
	model := Model{apps: []storeRepo.TargetApp{{ID: 42, AppType: "nginx", RootDir: "C:\\nginx", Enabled: true}}}
	view := model.View()
	if !strings.Contains(view, "────") {
		t.Fatalf("expected a horizontal separator below the application header:\n%s", view)
	}
}

func TestRegisteredAppsHeaderStaysOnOneLine(t *testing.T) {
	model := Model{width: 80, apps: []storeRepo.TargetApp{{AppType: "nginx", RootDir: "C:\\nginx"}}}
	view := model.View()
	for _, line := range strings.Split(view, "\n") {
		if strings.Contains(line, "类型") {
			if !strings.Contains(line, "异常") {
				t.Fatalf("application header wrapped: %q\n%s", line, view)
			}
			if lipgloss.Width(line) > 80 {
				t.Fatalf("application header exceeds viewport: width=%d line=%q", lipgloss.Width(line), line)
			}
			return
		}
	}
	t.Fatalf("application header not found:\n%s", view)
}

func TestViewNeverExceedsViewportWidthWithApplicationStatus(t *testing.T) {
	model := Model{
		width: 80,
		apps: []storeRepo.TargetApp{{
			ID:              1,
			AppType:         "nginx",
			RootDir:         `C:\\very-long-installation-directory`,
			Enabled:         true,
			SiteCount:       1,
			HttpsSiteCount:  1,
			SyncedSiteCount: 1,
		}},
	}

	for _, line := range strings.Split(model.View(), "\n") {
		if lipgloss.Width(line) > model.width {
			t.Fatalf("rendered line exceeds viewport: width=%d viewport=%d line=%q", lipgloss.Width(line), model.width, line)
		}
	}
}

func TestViewFitsTerminalHeightAfterScan(t *testing.T) {
	apps := make([]storeRepo.TargetApp, 0, 20)
	for i := 0; i < 20; i++ {
		apps = append(apps, storeRepo.TargetApp{AppType: "nginx", RootDir: fmt.Sprintf("C:\\Data\\very-long-installation-%d", i)})
	}
	model := Model{width: 120, height: 24, apps: apps}
	for i := 0; i < 10; i++ {
		model.logs = append(model.logs, fmt.Sprintf("扫描进度 %d", i))
	}
	view := model.View()
	if lipgloss.Height(view) > model.height {
		t.Fatalf("view overflows terminal height: got %d, want <= %d\n%s", lipgloss.Height(view), model.height, view)
	}
	if !strings.Contains(view, "应用扫描") || !strings.Contains(view, "执行日志") {
		t.Fatalf("expected menu and execution log to remain visible:\n%s", view)
	}
}

func TestExecutionLogWrapsLongEntriesWithinViewport(t *testing.T) {
	model := Model{width: 80, height: 24, logs: []string{strings.Repeat("证书同步失败：读取配置文件详细错误 ", 8)}}
	view := model.View()
	for _, line := range strings.Split(view, "\n") {
		if lipgloss.Width(line) > model.width {
			t.Fatalf("rendered line exceeds viewport width: width=%d line=%q", lipgloss.Width(line), line)
		}
	}
}

func TestViewConstrainsLongStatusWithinViewport(t *testing.T) {
	model := Model{width: 80, height: 24, status: strings.Repeat("扫描失败：配置文件路径过长 ", 8)}
	view := model.View()
	for _, line := range strings.Split(view, "\n") {
		if lipgloss.Width(line) >= model.width {
			t.Fatalf("status line exceeds the last terminal column: width=%d line=%q", lipgloss.Width(line), line)
		}
	}
	if lipgloss.Height(view) > model.height {
		t.Fatalf("long status overflows terminal height: got %d want <= %d", lipgloss.Height(view), model.height)
	}
}

func TestViewKeepsMultilineStatusOnOneRenderedLine(t *testing.T) {
	model := Model{width: 80, height: 24, status: "数据库错误\nSQL 详细信息\n第三行"}
	view := model.View()
	if strings.Contains(view, "数据库错误\nSQL 详细信息") {
		t.Fatalf("status must not inject extra lines into the frame:\n%s", view)
	}
}

func TestApplicationTableShowsIDBeforeTypeAndFixedCountColumns(t *testing.T) {
	rootWidth := 20
	app := storeRepo.TargetApp{ID: 42, AppType: "nginx", RootDir: `C:\\nginx`, Enabled: true, SiteCount: 1, HttpsSiteCount: 12, SyncedSiteCount: 3, FailedSiteCount: 4}
	row := formatApplicationRow(app, rootWidth)
	want := fixedColumn("42", 6) + " " + fixedColumn("nginx", 12) + " " + fixedColumn(app.RootDir, rootWidth) + " " +
		fixedColumn("1", applicationSiteWidth) + " " + fixedColumn("12", applicationHTTPSWidth) + " " + fixedColumn("3", applicationSyncedWidth) + " " + fixedColumn("4", applicationFailedWidth) + " " + fixedColumn(applicationSyncStatus(app), applicationStatusWidth)
	if row != want {
		t.Fatalf("expected ID before application type:\n got %q\nwant %q", row, want)
	}
}

func TestSiteListShowsSiteID(t *testing.T) {
	model := Model{
		screen: siteListScreen,
		managedSites: []storeRepo.AppSite{{
			ID: 24, PrimaryDomain: "example.com", Enabled: true,
		}},
	}
	view := model.View()
	if !strings.Contains(view, "ID") || !strings.Contains(view, "24") {
		t.Fatalf("expected site list to display the site ID:\n%s", view)
	}
}

func TestSiteListScrollsToKeepSelectedRowVisible(t *testing.T) {
	sites := make([]storeRepo.AppSite, 20)
	for i := range sites {
		sites[i] = storeRepo.AppSite{ID: uint(i + 1), PrimaryDomain: fmt.Sprintf("site-%02d.example.com", i+1), Enabled: true}
	}
	model := Model{screen: siteListScreen, width: 120, height: 31, managedSites: sites}
	for i := 0; i < 12; i++ {
		updated, _ := model.updateSiteList(tea.KeyMsg{Type: tea.KeyDown})
		model = updated.(Model)
	}

	visible := tableVisibleRows(model.height, len(sites))
	wantOffset := model.siteManageCursor - visible + 1
	if model.siteManageCursor != 12 || model.siteManageOffset != wantOffset {
		t.Fatalf("expected cursor and list offset to follow selection, cursor=%d offset=%d want=%d", model.siteManageCursor, model.siteManageOffset, wantOffset)
	}
	view := model.View()
	if !strings.Contains(view, "site-13.example.com") {
		t.Fatalf("expected selected site to remain visible after scrolling:\n%s", view)
	}
	if strings.Contains(view, "site-01.example.com") {
		t.Fatalf("expected sites above the visible page to be hidden:\n%s", view)
	}
}

func TestApplicationListScrollsToKeepSelectedRowVisible(t *testing.T) {
	apps := make([]storeRepo.TargetApp, 20)
	for i := range apps {
		apps[i] = storeRepo.TargetApp{ID: uint(i + 1), AppType: "nginx", RootDir: fmt.Sprintf("/srv/app-%02d", i+1), Enabled: true}
	}
	model := Model{screen: appManagementScreen, width: 120, height: 31, apps: apps}
	for i := 0; i < 12; i++ {
		updated, _ := model.updateAppManagement(tea.KeyMsg{Type: tea.KeyDown})
		model = updated.(Model)
	}

	visible := tableVisibleRows(model.height, len(apps))
	wantOffset := model.appManageCursor - visible + 1
	if model.appManageCursor != 12 || model.appManageOffset != wantOffset {
		t.Fatalf("expected cursor and application list offset to follow selection, cursor=%d offset=%d want=%d", model.appManageCursor, model.appManageOffset, wantOffset)
	}
	view := model.View()
	if !strings.Contains(view, "/srv/app-13") {
		t.Fatalf("expected selected application to remain visible after scrolling:\n%s", view)
	}
	if strings.Contains(view, "/srv/app-01") {
		t.Fatalf("expected applications above the visible page to be hidden:\n%s", view)
	}
}

func TestManagementTablesFitTerminalHeightWhileScrolling(t *testing.T) {
	apps := make([]storeRepo.TargetApp, 20)
	sites := make([]storeRepo.AppSite, 20)
	for i := range apps {
		apps[i] = storeRepo.TargetApp{ID: uint(i + 1), AppType: "nginx", RootDir: fmt.Sprintf("/srv/app-%02d", i+1), Enabled: true}
		sites[i] = storeRepo.AppSite{ID: uint(i + 1), PrimaryDomain: fmt.Sprintf("site-%02d.example.com", i+1), ConfigPath: "/etc/nginx/sites-enabled/site.conf", Enabled: true}
	}
	for _, model := range []Model{
		{screen: appManagementScreen, width: 120, height: 31, apps: apps, appManageCursor: 12, appManageOffset: 6},
		{screen: siteListScreen, width: 120, height: 31, managedSites: sites, siteManageCursor: 12, siteManageOffset: 6},
	} {
		if got := lipgloss.Height(model.View()); got > model.height {
			t.Fatalf("management table overflowed terminal: got %d, want <= %d", got, model.height)
		}
	}
}

func TestFixedColumnReservesActualEllipsisWidth(t *testing.T) {
	if got, want := fixedColumn("123456789012345", 12), "123456789..."; got != want {
		t.Fatalf("expected ellipsis to reserve its actual width:\n got %q\nwant %q", got, want)
	}
}

func TestWideTerminalExpandsPathColumns(t *testing.T) {
	if got := applicationRootColumnWidth(220); got <= 48 {
		t.Fatalf("expected a wide terminal to expand the application path column, got %d", got)
	}
	if got := siteConfigColumnWidth(220); got <= 64 {
		t.Fatalf("expected a wide terminal to expand the site config column, got %d", got)
	}
}

func TestApplicationRootWidthReservesStatusColumn(t *testing.T) {
	if got, want := applicationRootColumnWidth(100), 31; got != want {
		t.Fatalf("expected application path width to reserve the status column: got %d want %d", got, want)
	}
}

func TestSiteScanPersistsSitesForRegisteredApplications(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "conf", "site.conf")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server { listen 443 ssl; server_name example.com www.example.com; }"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenDatabase("file:tui-site-scan?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	repo := storeRepo.NewTargetAppRepository(db)
	siteRepo := storeRepo.NewAppSiteRepository(db)
	if err := repo.Add([]storeRepo.TargetApp{{RootDir: root, AppType: "nginx"}}); err != nil {
		t.Fatal(err)
	}
	apps, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}

	model := NewModel(repo, siteRepo, nil, testRegistry())
	updated, _ := model.Update(model.scanSites(apps)())
	model = updated.(Model)
	sites, err := siteRepo.ListSites(apps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if model.siteScanning || len(sites) != 1 || sites[0].PrimaryDomain != "example.com" || sites[0].SubdomainCount != 1 || !sites[0].Https {
		t.Fatalf("unexpected site scan result: model=%#v sites=%#v", model, sites)
	}
}

func TestSiteScanCompletionShowsDetailedCounts(t *testing.T) {
	model := Model{}
	updated, _ := model.Update(siteScanCompletedMsg{
		appCount:      2,
		siteCount:     15,
		disabledCount: 3,
		httpsCount:    9,
		newCount:      4,
	})
	model = updated.(Model)
	for _, expected := range []string{"发现 15 个站点", "禁用 3 个", "HTTPS 9 个", "新增 4 个"} {
		if !strings.Contains(model.status, expected) {
			t.Fatalf("expected site scan summary to contain %q, got %q", expected, model.status)
		}
	}
}

func TestSummarizeSiteScanCountsDisabledHTTPSAndNewSites(t *testing.T) {
	existing := []storeRepo.AppSite{
		{PrimaryDomain: "disabled.example.com", ConfigPath: "disabled.conf", Enabled: false},
		{PrimaryDomain: "enabled.example.com", ConfigPath: "enabled.conf", Enabled: true},
	}
	discovered := []storeRepo.AppSite{
		{PrimaryDomain: "disabled.example.com", ConfigPath: "disabled.conf", Https: true},
		{PrimaryDomain: "enabled.example.com", ConfigPath: "enabled.conf", Https: false},
		{PrimaryDomain: "new.example.com", ConfigPath: "new.conf", Https: true},
	}
	summary := summarizeSiteScan(existing, discovered)
	if summary.siteCount != 3 || summary.disabledCount != 1 || summary.httpsCount != 2 || summary.newCount != 1 {
		t.Fatalf("unexpected site scan summary: %#v", summary)
	}
}

func TestApplicationManagementViewsSitesAndDeletesApplication(t *testing.T) {
	db, err := store.OpenDatabase("file:application-management?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	repo := storeRepo.NewTargetAppRepository(db)
	siteRepo := storeRepo.NewAppSiteRepository(db)
	if err := repo.Add([]storeRepo.TargetApp{{RootDir: t.TempDir(), AppType: "nginx"}}); err != nil {
		t.Fatal(err)
	}
	apps, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := siteRepo.SyncSites(apps[0].ID, []storeRepo.AppSite{{PrimaryDomain: "example.com", ConfigPath: "site.conf"}}); err != nil {
		t.Fatal(err)
	}

	model := NewModel(repo, siteRepo, nil, testRegistry())
	model.menuCursor = 2
	updated, _ := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != appManagementScreen {
		t.Fatalf("expected application management screen, got %v", model.screen)
	}
	updated, _ = model.updateAppManagement(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != siteListScreen || len(model.managedSites) != 1 {
		t.Fatalf("expected site list screen, got %#v", model)
	}
	updated, _ = model.updateSiteList(tea.KeyMsg{Type: tea.KeyEsc})
	model = updated.(Model)
	updated, _ = model.updateAppManagement(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	model = updated.(Model)
	if model.screen != deleteAppConfirmScreen {
		t.Fatalf("expected deletion confirmation, got %v", model.screen)
	}
	updated, _ = model.updateDeleteAppConfirm(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	model = updated.(Model)
	if model.screen != appManagementScreen || len(model.apps) != 0 {
		t.Fatalf("expected empty application management after deletion, got %#v", model)
	}
	sites, err := siteRepo.ListSites(apps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 0 {
		t.Fatalf("expected deleted application sites, got %#v", sites)
	}
}

func TestSiteManagementCanDisableSite(t *testing.T) {
	db, err := store.OpenDatabase("file:site-management-disable?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	repo := storeRepo.NewTargetAppRepository(db)
	siteRepo := storeRepo.NewAppSiteRepository(db)
	if err := repo.Add([]storeRepo.TargetApp{{RootDir: t.TempDir(), AppType: "nginx"}}); err != nil {
		t.Fatal(err)
	}
	apps, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}
	if err := siteRepo.SyncSites(apps[0].ID, []storeRepo.AppSite{{PrimaryDomain: "ignore.example.com", ConfigPath: "site.conf", Https: true}}); err != nil {
		t.Fatal(err)
	}
	sites, err := siteRepo.ListSites(apps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	model := NewModel(repo, siteRepo, nil, testRegistry())
	model.screen = siteListScreen
	model.managedSites = sites
	model.managedApp = apps[0]
	if !strings.Contains(model.View(), "空格启用/禁用") || !strings.Contains(model.View(), "启用") {
		t.Fatalf("expected site management operation and status:\n%s", model.View())
	}
	updated, _ := model.updateSiteList(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{' '}})
	model = updated.(Model)
	if model.managedSites[0].Enabled || !strings.Contains(model.status, "已禁用站点") {
		t.Fatalf("expected managed site to be disabled, got %#v", model)
	}
	sites, err = siteRepo.ListSites(apps[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if sites[0].Enabled {
		t.Fatalf("expected disabled site to be persisted, got %#v", sites[0])
	}
}

func TestApplicationManagementViewShowsOperations(t *testing.T) {
	model := Model{
		screen: appManagementScreen,
		apps:   []storeRepo.TargetApp{{AppType: "nginx", RootDir: "C:\\nginx", Enabled: true}},
		width:  120,
	}
	if !strings.Contains(model.View(), "回车查看站点 · d 删除应用 · Esc 返回") {
		t.Fatalf("expected management operation prompt:\n%s", model.View())
	}
}

func TestHomeMenuSupportsLeftAndRightSelection(t *testing.T) {
	model := Model{menuCursor: 1}
	updated, _ := model.updateHome(tea.KeyMsg{Type: tea.KeyRight})
	model = updated.(Model)
	if model.menuCursor != 2 {
		t.Fatalf("expected right key to select next menu item, got %d", model.menuCursor)
	}
	updated, _ = model.updateHome(tea.KeyMsg{Type: tea.KeyLeft})
	model = updated.(Model)
	if model.menuCursor != 1 {
		t.Fatalf("expected left key to select previous menu item, got %d", model.menuCursor)
	}
}

func TestCertdSettingsMenuSavesJSONSetting(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-certd-settings?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	settings := storeRepo.NewSettingsRepository(db)
	model := NewModelWithSettings(nil, nil, settings, nil, testRegistry())
	model.menuCursor = 3
	updated, _ := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != certdSettingsScreen {
		t.Fatalf("expected Certd settings screen, got %v", model.screen)
	}
	model.certdInputs[0].SetValue("https://certd.example.com")
	model.certdInputs[1].SetValue("key-id")
	model.certdInputs[2].SetValue("key-secret")
	model.certdInputs[3].SetValue("web-01")
	model.certdInputs[4].SetValue("20")
	updated, _ = model.updateCertdSettings(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != homeScreen {
		t.Fatalf("expected return to home after save, got %v", model.screen)
	}
	value, err := settings.GetSetting(syncservice.CertdSettingKey)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(value, "key-secret") || !strings.Contains(value, "baseUrl") || !strings.Contains(value, "web-01") || !strings.Contains(value, "maxWaitMinutes") || !strings.Contains(value, "20") {
		t.Fatalf("unexpected persisted Certd setting: %s", value)
	}
}

type testHeartbeatReporter struct {
	called bool
}

func (r *testHeartbeatReporter) Report(context.Context) {
	r.called = true
}

func TestCertdSettingsSaveTriggersHeartbeat(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-certd-heartbeat?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	settings := storeRepo.NewSettingsRepository(db)
	reporter := &testHeartbeatReporter{}
	model := NewModelWithSettings(nil, nil, settings, nil, nil)
	model.SetHeartbeatReporter(reporter)
	model.certdInputs[0].SetValue("https://certd.example.com")
	model.certdInputs[1].SetValue("key-id")
	model.certdInputs[2].SetValue("key-secret")

	_, cmd := model.updateCertdSettings(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("保存成功后应返回心跳命令")
	}
	cmd()
	if !reporter.called {
		t.Fatal("保存接口设置后应立即触发心跳")
	}
}

func TestScheduleMenuOpensSettingsScreen(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-schedule-open?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	settings := storeRepo.NewSettingsRepository(db)
	model := NewModelWithSettings(nil, nil, settings, nil, testRegistry())
	updated, _ := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	model.screen = scheduledActionsScreen
	model.selectCursor = 1
	updated, _ = model.updateScheduledActions(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != scheduleSettingsScreen {
		t.Fatalf("expected schedule settings screen, got %v", model.screen)
	}
	if model.scheduleReturnScreen != scheduledActionsScreen {
		t.Fatalf("expected settings to return to scheduled actions, got %v", model.scheduleReturnScreen)
	}
	updated, _ = model.updateScheduleSettings(tea.KeyMsg{Type: tea.KeyEscape})
	model = updated.(Model)
	if model.screen != scheduledActionsScreen {
		t.Fatalf("expected settings escape to return to scheduled actions, got %v", model.screen)
	}
}

func TestScheduleSettingsSavesJSONSetting(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-schedule-save?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	settings := storeRepo.NewSettingsRepository(db)
	model := NewModelWithSettings(nil, nil, settings, nil, testRegistry())
	model.screen = scheduleSettingsScreen
	model.scheduleInput.SetValue("30 2 * * *")
	updated, _ := model.updateScheduleSettings(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != homeScreen {
		t.Fatalf("expected return home after save, got %v", model.screen)
	}
	value, err := settings.GetSetting(schedule.SettingKey)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(value, "30 2 * * *") || !strings.Contains(value, `"enabled":true`) {
		t.Fatalf("unexpected persisted schedule setting: %s", value)
	}
}

func TestScheduleSettingsToggleDisabledWithKey(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-schedule-toggle?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	settings := storeRepo.NewSettingsRepository(db)
	model := NewModelWithSettings(nil, nil, settings, nil, testRegistry())
	model.screen = scheduleSettingsScreen
	model.scheduleEnabled = true
	updated, _ := model.updateScheduleSettings(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	model = updated.(Model)
	if model.scheduleEnabled {
		t.Fatal("expected e key to disable schedule")
	}
	model.scheduleInput.SetValue("0 3 * * *")
	updated, _ = model.updateScheduleSettings(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	value, err := settings.GetSetting(schedule.SettingKey)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(value, `"enabled":false`) {
		t.Fatalf("expected persisted disabled schedule, got %s", value)
	}
}

func TestScheduleSettingsRejectsInvalidCron(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-schedule-invalid?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	settings := storeRepo.NewSettingsRepository(db)
	model := NewModelWithSettings(nil, nil, settings, nil, testRegistry())
	model.screen = scheduleSettingsScreen
	model.scheduleInput.SetValue("无效的 cron")
	updated, _ := model.updateScheduleSettings(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if model.screen != scheduleSettingsScreen {
		t.Fatalf("expected to stay on schedule screen after invalid cron, got %v", model.screen)
	}
	value, err := settings.GetSetting(schedule.SettingKey)
	if err != nil {
		t.Fatal(err)
	}
	if value != "" {
		t.Fatalf("expected invalid cron not persisted, got %s", value)
	}
}

func TestScheduleSettingsEscReturnsHome(t *testing.T) {
	model := NewModelWithSettings(nil, nil, nil, nil, testRegistry())
	model.screen = scheduleSettingsScreen
	updated, _ := model.updateScheduleSettings(tea.KeyMsg{Type: tea.KeyEscape})
	model = updated.(Model)
	if model.screen != homeScreen {
		t.Fatalf("expected esc to return home, got %v", model.screen)
	}
}

func TestServicesCommandOnlyWindows(t *testing.T) {
	if servicesCommand("windows") == nil {
		t.Fatal("expected windows services command")
	}
	if servicesCommand("linux") != nil {
		t.Fatal("expected no graphical services command on linux")
	}
}

func TestServicesConsoleHintMentionsSystemctl(t *testing.T) {
	if !strings.Contains(servicesConsoleHint("linux"), "systemctl") {
		t.Fatalf("expected systemctl hint, got %q", servicesConsoleHint("linux"))
	}
	if !strings.Contains(servicesConsoleHint("windows"), "services.msc") {
		t.Fatalf("expected services.msc hint, got %q", servicesConsoleHint("windows"))
	}
}

func TestServiceMenuOpensConsoleOrHint(t *testing.T) {
	var output bytes.Buffer
	opened := false
	model := Model{screen: scheduledActionsScreen, selectCursor: 4, logger: &testTUILogger{output: &output}, openServices: func() error {
		opened = true
		return nil
	}}
	updated, cmd := model.updateScheduledActions(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if runtime.GOOS == "windows" {
		if cmd == nil {
			t.Fatal("expected open services command on windows")
		}
		event, ok := cmd().(servicesOpenedMsg)
		if !ok || event.err != nil {
			t.Fatalf("expected services opened message, got %#v", event)
		}
		if !opened {
			t.Fatal("expected injected open services to be called")
		}
	} else {
		if cmd != nil {
			t.Fatal("expected no command on non-windows")
		}
		if !strings.Contains(model.status, "systemctl") {
			t.Fatalf("expected systemctl hint on non-windows, got %q", model.status)
		}
	}
}

func TestCertificateSyncProgressIsWrittenDuringExecution(t *testing.T) {
	progress := make(chan string, 1)
	progress <- "同步中：正在请求 example.com 证书"
	var output bytes.Buffer
	model := Model{syncing: true, syncProgressCh: progress, logger: &testTUILogger{output: &output}}

	updated, next := model.Update(syncProgressTickMsg{})
	model = updated.(Model)
	if next == nil || !strings.Contains(output.String(), "正在请求 example.com") {
		t.Fatalf("expected live sync progress log, got %q", output.String())
	}
}

func TestLogInfoUsesLogger(t *testing.T) {
	var output bytes.Buffer
	model := Model{logger: &testTUILogger{output: &output}}
	model.logInfo("扫描完成")
	if !strings.Contains(output.String(), "[INFO] 扫描完成") {
		t.Fatalf("expected info message to use logger, got %q", output.String())
	}
}

func TestCertdSettingsTypingQDoesNotQuit(t *testing.T) {
	model := Model{screen: certdSettingsScreen}
	model.certdInputs[0] = textinput.New()
	model.certdInputs[0].Focus()

	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	model = updated.(Model)
	if model.screen != certdSettingsScreen {
		t.Fatal("typing q in Certd settings must not quit the TUI")
	}
	if got := model.certdInputs[0].Value(); got != "q" {
		t.Fatalf("expected q to be inserted into the focused input, got %q", got)
	}
}

func TestUpdatePropagatesPanicToProgram(t *testing.T) {
	model := Model{screen: certdSettingsScreen, certdFocus: len(Model{}.certdInputs)}
	deferred := false
	func() {
		defer func() {
			if recover() != nil {
				deferred = true
			}
		}()
		model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	}()
	if !deferred {
		t.Fatal("expected Update panic to propagate to main")
	}
}

func TestApplicationManagementTogglesIISRestart(t *testing.T) {
	db, err := store.OpenDatabase("file:tui-iis-restart?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	repo := storeRepo.NewTargetAppRepository(db)
	if err := repo.Add([]storeRepo.TargetApp{{RootDir: t.TempDir(), AppType: "iis"}}); err != nil {
		t.Fatal(err)
	}
	model := NewModel(repo, nil, nil, testRegistry())
	model.menuCursor = 2
	model.width = 120
	model.height = 40
	updated, _ := model.updateHome(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(Model)
	if !strings.Contains(model.View(), "IIS 部署后重启：开启") {
		t.Fatal("expected IIS restart enabled by default")
	}
	key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}}
	updated, _ = model.updateAppManagement(key)
	model = updated.(Model)
	apps, err := repo.List()
	if err != nil || len(apps) != 1 || !apps[0].DisableIISRestart || !strings.Contains(model.View(), "IIS 部署后重启：关闭") {
		t.Fatalf("expected persisted disabled setting: %#v, %v", apps, err)
	}
	updated, _ = model.updateAppManagement(key)
	model = updated.(Model)
	apps, err = repo.List()
	if err != nil || len(apps) != 1 || apps[0].DisableIISRestart {
		t.Fatalf("expected restart enabled again: %#v, %v", apps, err)
	}
}
