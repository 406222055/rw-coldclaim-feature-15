const eventLabels = {
  temperature: "温度超标",
  delay: "配送延误",
  package_damage: "包装破损",
  shortage: "缺货少件",
};

const statusLabels = {
  pending: "待处理",
  approved: "已通过",
  rejected: "已驳回",
  more_info: "补充资料",
};

const roleLabels = {
  submitter: "提交人",
  handler: "处理人",
};

const ROLE_STORAGE_KEY = "coldchain_claim_role";
const SUBMITTER_STORAGE_KEY = "coldchain_claim_submitter";

const state = {
  claims: [],
  role: null,
  submitter: null,
};

const claimForm = document.querySelector("#claimForm");
const formMessage = document.querySelector("#formMessage");
const claimList = document.querySelector("#claimList");
const statusFilter = document.querySelector("#statusFilter");
const eventFilter = document.querySelector("#eventFilter");
const template = document.querySelector("#claimTemplate");
const formPanel = document.querySelector("#formPanel");
const formPanelHint = document.querySelector("#formPanelHint");
const listPanelHint = document.querySelector("#listPanelHint");

const roleModal = document.querySelector("#roleModal");
const roleBadge = document.querySelector("#roleBadge");
const roleName = document.querySelector("#roleName");
const switchRoleBtn = document.querySelector("#switchRoleBtn");
const confirmRoleBtn = document.querySelector("#confirmRoleBtn");
const submitterNameGroup = document.querySelector("#submitterNameGroup");
const submitterNameInput = document.querySelector("#submitterNameInput");
const roleRadios = document.querySelectorAll('input[name="roleSelect"]');

function buildHeaders() {
  const headers = { "Content-Type": "application/json" };
  if (state.role) headers["X-User-Role"] = state.role;
  if (state.submitter) headers["X-User-Submitter"] = encodeURIComponent(state.submitter);
  return headers;
}

function saveRoleState() {
  if (state.role) {
    localStorage.setItem(ROLE_STORAGE_KEY, state.role);
  } else {
    localStorage.removeItem(ROLE_STORAGE_KEY);
  }
  if (state.submitter) {
    localStorage.setItem(SUBMITTER_STORAGE_KEY, state.submitter);
  } else {
    localStorage.removeItem(SUBMITTER_STORAGE_KEY);
  }
}

function loadRoleState() {
  state.role = localStorage.getItem(ROLE_STORAGE_KEY);
  state.submitter = localStorage.getItem(SUBMITTER_STORAGE_KEY);
}

function clearRoleState() {
  state.role = null;
  state.submitter = null;
  localStorage.removeItem(ROLE_STORAGE_KEY);
  localStorage.removeItem(SUBMITTER_STORAGE_KEY);
}

function updateRoleIndicator() {
  if (!state.role) {
    roleBadge.textContent = "未选择";
    roleBadge.className = "role-badge";
    roleName.textContent = "";
    return;
  }
  roleBadge.textContent = roleLabels[state.role] || state.role;
  roleBadge.className = `role-badge role-${state.role}`;
  if (state.role === "submitter" && state.submitter) {
    roleName.textContent = `: ${state.submitter}`;
  } else {
    roleName.textContent = "";
  }
}

function showRoleModal(preselectRole = null) {
  roleModal.hidden = false;
  if (preselectRole) {
    roleRadios.forEach((r) => {
      r.checked = r.value === preselectRole;
    });
  }
  if (state.submitter) {
    submitterNameInput.value = state.submitter;
  }
  updateSubmitterNameVisibility();
}

function hideRoleModal() {
  roleModal.hidden = true;
}

function updateSubmitterNameVisibility() {
  const selectedRole = document.querySelector('input[name="roleSelect"]:checked')?.value;
  submitterNameGroup.style.display = selectedRole === "submitter" ? "block" : "none";
}

roleRadios.forEach((radio) => {
  radio.addEventListener("change", updateSubmitterNameVisibility);
});

switchRoleBtn.addEventListener("click", () => {
  showRoleModal(state.role);
});

confirmRoleBtn.addEventListener("click", () => {
  const selectedRole = document.querySelector('input[name="roleSelect"]:checked')?.value;
  const submitterInputValue = submitterNameInput.value.trim();

  if (!selectedRole) {
    alert("请选择一个身份角色");
    return;
  }
  if (selectedRole === "submitter" && !submitterInputValue) {
    alert("作为提交人，请输入您的名称标识");
    return;
  }

  state.role = selectedRole;
  state.submitter = selectedRole === "submitter" ? submitterInputValue : null;
  saveRoleState();
  updateRoleIndicator();
  applyRoleToUI();
  hideRoleModal();
  Promise.all([loadClaims(), loadStats()]);
});

claimForm.addEventListener("submit", async (event) => {
  event.preventDefault();
  if (state.role !== "submitter") {
    setMessage("只有提交人身份可以创建赔付申请", "error");
    return;
  }
  const form = new FormData(claimForm);
  const payload = {
    shipmentNo: form.get("shipmentNo"),
    storeName: form.get("storeName"),
    contactName: form.get("contactName"),
    eventType: form.get("eventType"),
    temperatureCelsius: Number(form.get("temperatureCelsius")),
    requestedAmount: Number(form.get("requestedAmount")),
    description: form.get("description"),
  };

  setMessage("正在提交...", "");
  try {
    const response = await fetch("/api/claims", {
      method: "POST",
      headers: buildHeaders(),
      body: JSON.stringify(payload),
    });
    const result = await response.json();
    if (!response.ok) {
      throw new Error(result.error || "提交失败");
    }
    claimForm.reset();
    claimForm.elements.temperatureCelsius.value = "8.5";
    setMessage("赔付申请已创建。", "success");
    await Promise.all([loadClaims(), loadStats()]);
  } catch (error) {
    setMessage(error.message, "error");
  }
});

statusFilter.addEventListener("change", loadClaims);
eventFilter.addEventListener("change", loadClaims);

function applyRoleToUI() {
  if (state.role === "handler") {
    formPanel.style.display = "none";
    listPanelHint.textContent = "查看全部申请，处理待处理的赔付申请";
  } else if (state.role === "submitter") {
    formPanel.style.display = "";
    formPanelHint.textContent = `以 ${state.submitter || ""} 身份提交新的赔付申请`;
    listPanelHint.textContent = "查看自己提交的赔付申请及处理进度";
  } else {
    formPanel.style.display = "none";
    listPanelHint.textContent = "请先选择身份角色";
  }
}

async function loadClaims() {
  if (!state.role) {
    claimList.innerHTML = `<div class="empty">请先选择身份角色后查看申请列表</div>`;
    return;
  }
  const query = new URLSearchParams();
  if (statusFilter.value) query.set("status", statusFilter.value);
  if (eventFilter.value) query.set("eventType", eventFilter.value);

  try {
    const response = await fetch(`/api/claims?${query.toString()}`, {
      headers: buildHeaders(),
    });
    const result = await response.json();
    if (!response.ok) {
      if (result.errorCode === "ROLE_REQUIRED" || result.errorCode === "SUBMITTER_REQUIRED") {
        clearRoleState();
        updateRoleIndicator();
        showRoleModal();
      }
      throw new Error(result.error || "读取失败");
    }
    state.claims = result;
    renderClaims();
  } catch (error) {
    claimList.innerHTML = `<div class="empty">${escapeHTML(error.message)}</div>`;
  }
}

async function loadStats() {
  try {
    const response = await fetch("/api/stats", {
      headers: buildHeaders(),
    });
    const result = await response.json();
    if (response.ok && result) {
      renderSummary(result.visible || result);
    } else {
      if (result.errorCode === "ROLE_REQUIRED" || result.errorCode === "INVALID_ROLE" || result.errorCode === "SUBMITTER_REQUIRED") {
        clearRoleState();
        updateRoleIndicator();
        applyRoleToUI();
        showRoleModal();
      }
      renderSummaryFromClaims();
    }
  } catch {
    renderSummaryFromClaims();
  }
}

function renderClaims() {
  claimList.replaceChildren();
  if (state.claims.length === 0) {
    const empty = document.createElement("div");
    empty.className = "empty";
    if (state.role === "submitter") {
      empty.textContent = "您还没有提交过赔付申请";
    } else {
      empty.textContent = "暂无符合条件的赔付申请";
    }
    claimList.append(empty);
    return;
  }

  state.claims.forEach((claim) => {
    const node = template.content.firstElementChild.cloneNode(true);
    node.querySelector("h3").textContent = `${claim.shipmentNo} · ${claim.storeName}`;
    node.querySelector(".meta").textContent = `${eventLabels[claim.eventType]} · ${claim.contactName} · ${formatTime(claim.createdAt)}`;

    const submitterInfo = node.querySelector(".submitter-info");
    if (state.role === "handler") {
      submitterInfo.textContent = `提交人：${claim.submitter || "未知"}`;
      submitterInfo.style.display = "";
    } else {
      submitterInfo.style.display = "none";
    }

    node.querySelector(".amount-block strong").textContent = formatMoney(claim.requestedAmount);
    node.querySelector(".description").textContent = claim.description;

    const status = node.querySelector(".status-pill");
    status.textContent = statusLabels[claim.status];
    status.classList.add(`status-${claim.status}`);

    const details = node.querySelector(".details");
    details.append(
      detailItem("到货温度", `${claim.temperatureCelsius.toFixed(1)} C`),
      detailItem("处理状态", statusLabels[claim.status]),
      detailItem("赔付金额", formatMoney(claim.approvedAmount)),
      detailItem("处理说明", claim.handlerNote || "未处理")
    );

    const resolveForm = node.querySelector(".resolve-form");
    if (state.role === "handler" && claim.status === "pending") {
      resolveForm.hidden = false;
      resolveForm.addEventListener("submit", (event) => resolveClaim(event, claim.id));
      resolveForm.elements.status.addEventListener("change", () => syncApprovedAmount(resolveForm));
      syncApprovedAmount(resolveForm);
    } else {
      resolveForm.hidden = true;
    }

    claimList.append(node);
  });

  if (state.claims.length > 0) {
    renderSummaryFromClaims();
  }
}

async function resolveClaim(event, id) {
  event.preventDefault();
  if (state.role !== "handler") {
    setMessage("只有处理人身份可以处理赔付申请", "error");
    return;
  }
  const form = event.currentTarget;
  const status = form.elements.status.value;
  const payload = {
    status,
    approvedAmount: status === "approved" ? Number(form.elements.approvedAmount.value) : 0,
    handlerNote: form.elements.handlerNote.value,
  };

  try {
    const response = await fetch(`/api/claims/${encodeURIComponent(id)}`, {
      method: "PATCH",
      headers: buildHeaders(),
      body: JSON.stringify(payload),
    });
    const result = await response.json();
    if (!response.ok) {
      if (result.errorCode === "PERMISSION_DENIED") {
        setMessage(`权限不足：${result.error}`, "error");
      } else {
        throw new Error(result.error || "处理失败");
      }
      return;
    }
    setMessage("处理结果已保存。", "success");
    await Promise.all([loadClaims(), loadStats()]);
  } catch (error) {
    setMessage(error.message, "error");
  }
}

function syncApprovedAmount(form) {
  const approved = form.elements.status.value === "approved";
  form.elements.approvedAmount.disabled = !approved;
  form.elements.approvedAmount.required = approved;
  if (!approved) {
    form.elements.approvedAmount.value = "";
  }
}

function renderSummary(stats) {
  document.querySelector("#totalCount").textContent = String(stats.totalCount ?? 0);
  document.querySelector("#pendingCount").textContent = String(stats.pendingCount ?? 0);
  document.querySelector("#approvedAmount").textContent = formatMoney(stats.approvedAmount ?? 0);
}

function renderSummaryFromClaims() {
  const allClaims = state.claims;
  const pending = allClaims.filter((claim) => claim.status === "pending").length;
  const approvedAmount = allClaims.reduce((sum, claim) => sum + claim.approvedAmount, 0);
  document.querySelector("#totalCount").textContent = String(allClaims.length);
  document.querySelector("#pendingCount").textContent = String(pending);
  document.querySelector("#approvedAmount").textContent = formatMoney(approvedAmount);
}

function detailItem(label, value) {
  const item = document.createElement("span");
  const title = document.createElement("strong");
  title.textContent = label;
  item.append(title, document.createTextNode(value));
  return item;
}

function formatMoney(value) {
  return new Intl.NumberFormat("zh-CN", {
    style: "currency",
    currency: "CNY",
    maximumFractionDigits: 2,
  }).format(value || 0);
}

function formatTime(value) {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return value;
  return new Intl.DateTimeFormat("zh-CN", {
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date);
}

function setMessage(text, type) {
  formMessage.textContent = text;
  formMessage.className = `message ${type || ""}`.trim();
}

function escapeHTML(value) {
  return value.replace(/[&<>"']/g, (char) => {
    const replacements = {
      "&": "&amp;",
      "<": "&lt;",
      ">": "&gt;",
      '"': "&quot;",
      "'": "&#039;",
    };
    return replacements[char];
  });
}

function init() {
  loadRoleState();
  updateRoleIndicator();

  if (!state.role) {
    showRoleModal();
    applyRoleToUI();
    claimList.innerHTML = `<div class="empty">请先选择身份角色以查看赔付申请</div>`;
    return;
  }

  if (state.role === "submitter" && !state.submitter) {
    clearRoleState();
    showRoleModal("submitter");
    applyRoleToUI();
    return;
  }

  applyRoleToUI();
  Promise.all([loadClaims(), loadStats()]);
}

init();
