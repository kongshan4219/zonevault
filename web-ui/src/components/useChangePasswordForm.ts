import { useState } from "react";
import { ApiError } from "../api/client";
import { changePassword } from "../api/auth";

// 主动改密弹窗(ChangePasswordDialog)和强制改密全屏页(ForcedChangePassword)
// 共用同一套字段、校验顺序和状态机(docs/slices/19-web-change-password.md
// §3),只有成功/退出之后的呈现不同,所以把这部分抽成一个共享 hook,两处各自
// 只负责渲染。

export function useChangePasswordForm(onSuccess: () => void) {
  const [currentPassword, setCurrentPasswordRaw] = useState("");
  const [newPassword, setNewPasswordRaw] = useState("");
  const [confirmPassword, setConfirmPasswordRaw] = useState("");
  const [currentInvalid, setCurrentInvalid] = useState(false);
  const [newInvalid, setNewInvalid] = useState(false);
  const [confirmInvalid, setConfirmInvalid] = useState(false);
  const [currentError, setCurrentError] = useState<string | null>(null);
  const [newError, setNewError] = useState<string | null>(null);
  const [confirmError, setConfirmError] = useState<string | null>(null);
  const [topError, setTopError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [success, setSuccess] = useState(false);

  function setCurrentPassword(v: string) {
    setCurrentPasswordRaw(v);
    setCurrentInvalid(false);
    setCurrentError(null);
  }
  function setNewPassword(v: string) {
    setNewPasswordRaw(v);
    setNewInvalid(false);
    setNewError(null);
  }
  function setConfirmPassword(v: string) {
    setConfirmPasswordRaw(v);
    setConfirmInvalid(false);
    setConfirmError(null);
  }

  // 就绪态只要求三个字段非空,新旧密码是否一致、新密码长度是否达标都放到
  // 提交之后校验,不提前禁用(§3,延续 HomeShell 弹窗的校验时机)。
  const canSubmit = currentPassword.trim() !== "" && newPassword !== "" && confirmPassword !== "" && !submitting;

  function reset() {
    setCurrentPasswordRaw("");
    setNewPasswordRaw("");
    setConfirmPasswordRaw("");
    setCurrentInvalid(false);
    setNewInvalid(false);
    setConfirmInvalid(false);
    setCurrentError(null);
    setNewError(null);
    setConfirmError(null);
    setTopError(null);
    setSubmitting(false);
    setSuccess(false);
  }

  async function submit() {
    if (!canSubmit) return;
    setCurrentInvalid(false);
    setNewInvalid(false);
    setConfirmInvalid(false);
    setCurrentError(null);
    setNewError(null);
    setConfirmError(null);
    setTopError(null);

    if (newPassword !== confirmPassword) {
      setConfirmInvalid(true);
      setConfirmError("两次输入的新密码不一致。");
      return;
    }

    setSubmitting(true);
    try {
      await changePassword(currentPassword, newPassword);
      setSubmitting(false);
      setSuccess(true);
      onSuccess();
    } catch (err) {
      setSubmitting(false);
      const apiErr = err instanceof ApiError ? err : new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
      switch (apiErr.code) {
        case "OLD_PASSWORD_INCORRECT":
          setCurrentPasswordRaw("");
          setCurrentInvalid(true);
          setCurrentError("当前密码不正确，请重新输入。");
          break;
        case "INVALID_REQUEST":
          setNewInvalid(true);
          setNewError("新密码至少需要 8 位。");
          break;
        default:
          setTopError(apiErr.message || "无法连接到服务器，请检查网络后重试。");
      }
    }
  }

  return {
    currentPassword,
    newPassword,
    confirmPassword,
    setCurrentPassword,
    setNewPassword,
    setConfirmPassword,
    currentInvalid,
    newInvalid,
    confirmInvalid,
    currentError,
    newError,
    confirmError,
    topError,
    submitting,
    success,
    canSubmit,
    submit,
    reset,
  };
}
