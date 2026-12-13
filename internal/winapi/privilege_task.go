//go:build windows && amd64

package winapi

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const (
	SeIncreaseQuotaPrivilege        uint32 = 5
	SeProfileSingleProcessPrivilege uint32 = 13
	SeDebugPrivilege                uint32 = 20

	autostartTaskName          = "Soide_Autostart"
	taskCreateOrUpdate uintptr = 6
	taskLogonInteractiveToken uintptr = 3
	clsctxInprocServer uintptr = 0x1
)

var (
	modOleAut32        = syscall.NewLazyDLL("oleaut32.dll")
	procSysAllocString = modOleAut32.NewProc("SysAllocString")
	procSysFreeString  = modOleAut32.NewProc("SysFreeString")

	clsidTaskScheduler = GUID{0x0F87369F, 0xA4E5, 0x4CFC, [8]byte{0xBD, 0x3E, 0x73, 0xE6, 0x15, 0x45, 0x72, 0xDD}}
	iidITaskService    = GUID{0x2FABA4C7, 0x4DA9, 0x4013, [8]byte{0x96, 0x97, 0x20, 0xCC, 0x3F, 0xD4, 0x0F, 0x85}}
)

type comVariant struct {
	vt       uint16
	reserved [3]uint16
	data     [2]uint64
}

func init() {
	if sz := unsafe.Sizeof(comVariant{}); sz != 24 {
		panic(fmt.Sprintf("winapi: comVariant x64 size mismatch: got %d, want 24", sz))
	}
}

func enableRequiredPrivilegesWith(adjust func(uint32, bool) error) error {
	errProf := adjust(SeProfileSingleProcessPrivilege, true)
	errQuota := adjust(SeIncreaseQuotaPrivilege, true)
	// Best-effort SeDebugPrivilege allows least-privilege quota handles on sandboxed renderer processes.
	_ = adjust(SeDebugPrivilege, true)
	if errProf != nil && errQuota != nil {
		return fmt.Errorf("请以管理员身份运行（缺少内核内存列表清理特权: %w; %w）", errProf, errQuota)
	}
	if errProf != nil {
		return fmt.Errorf("SeProfileSingleProcessPrivilege 未就绪: %w", errProf)
	}
	if errQuota != nil {
		return fmt.Errorf("SeIncreaseQuotaPrivilege 未就绪: %w", errQuota)
	}
	return nil
}

func EnableRequiredPrivileges() error {
	return enableRequiredPrivilegesWith(adjustPrivilege)
}

func adjustPrivilege(priv uint32, enable bool) error {
	var enableByte byte
	if enable {
		enableByte = 1
	}
	var prevState byte
	status, _, _ := procRtlAdjustPrivilege.Call(
		uintptr(priv),
		uintptr(enableByte),
		0,
		uintptr(unsafe.Pointer(&prevState)),
	)
	if status != StatusSuccess {
		return fmt.Errorf("RtlAdjustPrivilege(%d) NTSTATUS 0x%X", priv, uint32(status))
	}
	return nil
}

func allocBSTR(s string) (uintptr, error) {
	u16, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return 0, err
	}
	bstr, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(u16)))
	if bstr == 0 {
		return 0, fmt.Errorf("SysAllocString failed")
	}
	return bstr, nil
}

func freeBSTR(bstr uintptr) {
	if bstr != 0 {
		_, _, _ = procSysFreeString.Call(bstr)
	}
}

func connectRootTaskFolder() (pService uintptr, pRootFolder uintptr, needUninit bool, err error) {
	hr, _, _ := procCoInitializeEx.Call(0, coInitMultithreaded)
	needUninit = hr == sOK || hr == sFalse
	if !needUninit && uint32(hr) != uint32(rpcEChangedMode) {
		return 0, 0, false, fmt.Errorf("CoInitializeEx failed: 0x%X", uint32(hr))
	}

	hr, _, _ = procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidTaskScheduler)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidITaskService)),
		uintptr(unsafe.Pointer(&pService)),
	)
	if hr != sOK || pService == 0 {
		if needUninit {
			procCoUninitialize.Call()
		}
		return 0, 0, false, fmt.Errorf("CoCreateInstance(ITaskService) failed: 0x%X", uint32(hr))
	}

	var vServer, vUser, vDomain, vPass comVariant
	hr, _, _ = syscall.SyscallN(
		vtblMethod(pService, 10),
		pService,
		uintptr(unsafe.Pointer(&vServer)),
		uintptr(unsafe.Pointer(&vUser)),
		uintptr(unsafe.Pointer(&vDomain)),
		uintptr(unsafe.Pointer(&vPass)),
	)
	if hr != sOK {
		comRelease(pService)
		if needUninit {
			procCoUninitialize.Call()
		}
		return 0, 0, false, fmt.Errorf("ITaskService::Connect failed: 0x%X", uint32(hr))
	}

	rootBSTR, errBSTR := allocBSTR(`\`)
	if errBSTR != nil {
		comRelease(pService)
		if needUninit {
			procCoUninitialize.Call()
		}
		return 0, 0, false, errBSTR
	}
	defer freeBSTR(rootBSTR)

	hr, _, _ = syscall.SyscallN(
		vtblMethod(pService, 7),
		pService,
		rootBSTR,
		uintptr(unsafe.Pointer(&pRootFolder)),
	)
	if hr != sOK || pRootFolder == 0 {
		comRelease(pService)
		if needUninit {
			procCoUninitialize.Call()
		}
		return 0, 0, false, fmt.Errorf("ITaskService::GetFolder(\\) failed: 0x%X", uint32(hr))
	}

	return pService, pRootFolder, needUninit, nil
}

func IsAutostartTaskRegistered() bool {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	pService, pFolder, needUninit, err := connectRootTaskFolder()
	if err != nil {
		return false
	}
	defer func() {
		comRelease(pFolder)
		comRelease(pService)
		if needUninit {
			procCoUninitialize.Call()
		}
	}()

	nameBSTR, err := allocBSTR(autostartTaskName)
	if err != nil {
		return false
	}
	defer freeBSTR(nameBSTR)

	var pTask uintptr
	hr, _, _ := syscall.SyscallN(
		vtblMethod(pFolder, 13),
		pFolder,
		nameBSTR,
		uintptr(unsafe.Pointer(&pTask)),
	)
	if hr == sOK && pTask != 0 {
		comRelease(pTask)
		return true
	}
	return false
}

func SetAutostartTask(enable bool, exePath string) error {
	if enable && strings.TrimSpace(exePath) == "" {
		return errors.New("无法解析当前可执行文件路径")
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	pService, pFolder, needUninit, err := connectRootTaskFolder()
	if err != nil {
		return err
	}
	defer func() {
		comRelease(pFolder)
		comRelease(pService)
		if needUninit {
			procCoUninitialize.Call()
		}
	}()

	nameBSTR, err := allocBSTR(autostartTaskName)
	if err != nil {
		return err
	}
	defer freeBSTR(nameBSTR)

	if !enable {
		hr, _, _ := syscall.SyscallN(
			vtblMethod(pFolder, 15),
			pFolder,
			nameBSTR,
			0,
		)
		if hr != sOK && uint32(hr) != 0x80070002 {
			return fmt.Errorf("ITaskFolder::DeleteTask failed: 0x%X", uint32(hr))
		}
		return nil
	}

	absExe, errAbs := filepath.Abs(exePath)
	if errAbs == nil {
		exePath = absExe
	}
	workDir := filepath.Dir(exePath)
	xmlDef := buildTaskXML(exePath, workDir, currentUserSID())
	xmlBSTR, err := allocBSTR(xmlDef)
	if err != nil {
		return err
	}
	defer freeBSTR(xmlBSTR)

	var vUser, vPass, vSDDL comVariant
	var pRegTask uintptr

	hr, _, _ := syscall.SyscallN(
		vtblMethod(pFolder, 16),
		pFolder,
		nameBSTR,
		xmlBSTR,
		taskCreateOrUpdate,
		uintptr(unsafe.Pointer(&vUser)),
		uintptr(unsafe.Pointer(&vPass)),
		taskLogonInteractiveToken,
		uintptr(unsafe.Pointer(&vSDDL)),
		uintptr(unsafe.Pointer(&pRegTask)),
	)
	if hr != sOK {
		return fmt.Errorf("ITaskFolder::RegisterTask failed: 0x%X（需管理员权限）", uint32(hr))
	}
	comRelease(pRegTask)
	return nil
}

func currentUserSID() string {
	tok, err := syscall.OpenCurrentProcessToken()
	if err != nil || tok == 0 {
		return ""
	}
	defer tok.Close()

	tu, err := tok.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return ""
	}
	sid, err := tu.User.Sid.String()
	if err != nil {
		return ""
	}
	return sid
}

func buildTaskXML(exePath, workDir, userID string) string {
	esc := func(s string) string {
		r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
		return r.Replace(s)
	}
	triggerUser := ""
	principalUser := ""
	if trimmed := strings.TrimSpace(userID); trimmed != "" {
		uidEsc := esc(trimmed)
		triggerUser = "\n      <UserId>" + uidEsc + "</UserId>"
		principalUser = "\n      <UserId>" + uidEsc + "</UserId>"
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Description>Soide Native Memory Governor and Battery Saver (UAC-Free Tray Autostart)</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <Delay>PT3S</Delay>%s
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">%s
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>HighestAvailable</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>true</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>"%s"</Command>
      <Arguments>-minimized</Arguments>
      <WorkingDirectory>%s</WorkingDirectory>
    </Exec>
  </Actions>
</Task>`, triggerUser, principalUser, esc(exePath), esc(workDir))
}
