"use strict";

const $ = id => document.getElementById(id);
const text = (id, value) => { if ($(id).textContent !== value) $(id).textContent = value; };
const phase = {
  starting: "正在启动", screening: "正在筛选", locked: "已锁定", recovering: "寻找同区替补",
  verifying: "正在复核", switching: "切换中", heartbeat: "心跳检测", blocked: "已阻断", stopped: "已停止"
};
const names = new Intl.DisplayNames(["zh-CN"], {type:"region"});
const country = code => /^[A-Z]{2}$/.test(code) ? names.of(code) : "";
const clock = new Intl.DateTimeFormat("zh-CN", {hour12:false,timeStyle:"medium"});
const time = iso => iso ? clock.format(new Date(iso)) : "—";
const regions = () => [...new Set($("order").value.toUpperCase().split(/[\s,，、]+/).filter(Boolean))];
const dialog = $("dialog");
let state, pending = false, online = false, notification, refreshTimer, sequence = 0;
let page = 1, previousRows = "", previousRegions = "";

function warn(id, message) {
  text(id, message || "");
  $(id).hidden = !message;
}
function notify(message) {
  clearTimeout(notification);
  warn("notice", message);
  notification = setTimeout(() => { $("notice").hidden = true; }, 4600);
}

function controls() {
  const busy = pending || state?.busy;
  const disabled = !online || busy;
  document.body.classList.toggle("loading", !!busy);
  $("kernel").classList.toggle("live", online && state.running);
  text("kernel", !online ? "连接断开" : busy ? "处理中" :
    state.running ? "内核运行中" : state.configured ? "内核停止" : "尚未配置");
  for (const id of ["settings","import","save"]) $(id).disabled = disabled;
  $("refresh").disabled = disabled || !state?.configured;
  $("next").disabled = disabled || !state?.current;
  $("retry").disabled = disabled || !state?.running;
  for (const id of ["system","tun"]) $(id).disabled = disabled || (!state?.running && !state?.[id]);
  for (const button of $("regions").children) button.disabled = disabled || !state?.running;
  text("save", pending ? "应用中…" : "保存并应用");
  text("import", pending ? "导入中…" : "导入并启动");
}

function render(s) {
  state = s;
  warn("warning", s.error);
  $("route").hidden = !s.configured;
  $("setup").hidden = s.configured;
  if (s.configured) $("first").value = "";
  const current = s.candidates.find(n => n.name === s.current);
  text("state", phase[s.state] || "等待中");
  $("state").classList.toggle("wait", !s.current);
  const label = s.current ? country(s.country) : !s.running ? "内核未启动" :
    s.state === "blocked" ? "暂无合格节点" : "正在验证出口";
  const code = document.createElement("span");
  code.textContent = s.country;
  $("location").replaceChildren(label, code);
  text("node", s.current || (s.running ? "选定节点前暂停转发 AI 流量" : "请尝试更新订阅或检查设置"));
  $("node").title = s.current;
  text("activity", s.active ? "AI 会话活跃" : !s.current ? "等待锁定" :
    s.state === "locked" ? "空闲休眠" : "正在检测");
  text("latency", current?.checkedAt ? current.latencyMs + " ms" : "—");
  text("since", s.current ? time(s.changedAt) : "—");
  $("since").title = s.current && s.changedAt ? new Date(s.changedAt).toLocaleString() : "";
  text("address", "127.0.0.1:" + s.mixedPort);
  for (const id of ["system", "tun"]) $(id).setAttribute("aria-checked", String(s[id]));
  text("modeHint", s.tun ? "正在通过虚拟网卡接管流量" : s.system ? "系统代理已指向本机混合端口" :
    s.running ? "未接管系统，可在应用中手动设置代理" : "内核启动后可开启接管");
  if (previousRegions !== s.regions.join()) {
    previousRegions = s.regions.join();
    $("regions").replaceChildren(...["", ...s.regions].map(region => {
      const btn = document.createElement("button");
      btn.dataset.region = region;
      btn.textContent = region ? country(region) + " " + region : "自动";
      btn.onclick = () => { if (region !== state.locked) act({action:"region", region}); };
      return btn;
    }));
  }
  for (const b of $("regions").children) b.setAttribute("aria-pressed", String(b.dataset.region === s.locked));
  table();
}

function classify(n) {
  const ok = n.trace && n.openai && n.google && !n.reason;
  const cool = Date.parse(n.cooldownUntil) > Date.now();
  const outside = n.country && (!state.regions.includes(n.country) || state.locked && n.country !== state.locked);
  return {ok, cool, outside, failed: !ok && !!n.checkedAt, waiting: !n.checkedAt};
}

function row(n) {
  const tr = document.createElement("tr");
  const cell = (value, cls = "") => {
    const td = tr.insertCell();
    td.textContent = value;
    td.className = cls;
    return td;
  };
  const mark = (tested, ok) => ok ? cell("✓ 通过", "good") : tested ? cell("未通过", "bad") : cell("—", "dim");
  const f = classify(n);
  const current = n.name === state.current;
  if (current) tr.className = "current";
  const name = cell(n.name);
  name.title = n.name;
  name.dir = "auto";
  cell(n.country || "—").title = country(n.country);
  mark(n.trace, n.openai);
  mark(n.openai, n.google);
  cell(n.checkedAt ? n.latencyMs + " ms" : "—");
  const tag = document.createElement("span");
  const [label, theme] = current ? ["当前锁定","good"] : f.cool ? ["冷却至 " + time(n.cooldownUntil),"cool"] :
    f.outside ? ["地区不符","dim"] : f.ok ? ["可用","good"] :
    f.waiting ? ["尚未检测","dim"] : [n.reason || "探测未通过","bad"];
  tag.className = "tag " + theme;
  tag.textContent = label;
  tag.title = n.reason;
  cell("").append(tag);
  cell(time(n.checkedAt)).title = n.checkedAt ? new Date(n.checkedAt).toLocaleString() : "";
  return tr;
}
function table() {
  if (!state) return;
  const query = $("search").value.toLowerCase().trim();
  const filter = $("filter").value;
  const list = state.candidates.filter(n =>
    (!query || (n.name + " " + n.country + " " + country(n.country)).toLowerCase().includes(query)) &&
    (!filter || classify(n)[filter]));
  const selected = list.findIndex(n => n.name === state.current);
  if (selected > 0) list.unshift(list.splice(selected, 1)[0]);
  const perPage = 30, pages = Math.max(1, Math.ceil(list.length / perPage));
  page = Math.max(1, Math.min(page, pages));
  text("count", (query || filter ? list.length + " / " : "") + state.candidates.length);
  $("pages").hidden = pages === 1;
  $("prev").disabled = page <= 1;
  $("more").disabled = page >= pages;
  text("page", page + " / " + pages);
  $("empty").hidden = list.length > 0;
  text("empty", !state.configured ? "导入订阅后，可在这里查看每个节点的真实出口与双探针结果。" :
    state.candidates.length ? "没有符合筛选条件的节点" : "尚无节点，请检查订阅");
  const items = list.slice((page-1)*perPage, page*perPage);
  const key = JSON.stringify([state.current, state.regions, state.locked, items, items.map(n => classify(n).cool)]);
  if (previousRows !== key) {
    previousRows = key;
    $("rows").replaceChildren(...items.map(row));
  }
}
$("search").oninput = $("filter").onchange = () => { page = 1; table(); };
$("prev").onclick = () => { page--; table(); };
$("more").onclick = () => { page++; table(); };

// A late GET must never undo a newer action. Only the visible console polls.
async function poll() {
  clearTimeout(refreshTimer);
  if (pending || document.hidden && state) return;
  const id = ++sequence;
  try {
    const res = await fetch("/api/state", {cache:"no-store",signal:AbortSignal.timeout(7000)});
    if (!res.ok) throw Error();
    const data = await res.json();
    if (id !== sequence) return;
    data.candidates ??= [];
    data.processes ??= [];
    render(data);
    online = true;
  } catch {
    if (id !== sequence) return;
    online = false;
    warn("warning", "无法连接本机控制台。请检查托盘程序是否仍在运行。");
  }
  controls();
  if (!document.hidden) refreshTimer = setTimeout(poll, 3000);
}
document.addEventListener("visibilitychange", poll);

async function act(command) {
  if (pending || !online || state.busy) return;
  pending = true;
  sequence++;
  clearTimeout(refreshTimer);
  warn("formError", "");
  controls();
  try {
    const response = await fetch("/api/action", {
      method:"POST", cache:"no-store", redirect:"error",
      headers:{"Content-Type":"application/json","X-Steady-Token":state.token},
      body:JSON.stringify(command)
    });
    const data = await response.json();
    if (!response.ok || !data.ok) {
      const message = data.error || "操作未完成，请检查配置。";
      if (dialog.open) warn("formError", message);
      else notify(message);
    } else {
      if (command.action === "save") {
        $("first").value = "";
        dialog.close();
      }
      const messages = {save:"设置已应用",refresh:"订阅已更新",retry:"检测完成",region:"地区策略已应用",
        next:"已切换同区节点，原节点冷却 30 分钟",system:"系统代理设置已更新",tun:"TUN 设置已更新"};
      notify(messages[command.action]);
    }
  } catch {
    const message = "无法确认操作结果，请检查本机控制台连接。";
    if (dialog.open) warn("formError", message);
    else notify(message);
  } finally {
    pending = false;
    await poll();
  }
}
for (const action of ["next", "retry", "refresh"]) $(action).onclick = () => act({action});
for (const action of ["tun", "system"]) $(action).onclick = () => act({action,enabled:!state[action]});

function lockOptions(wanted) {
  const codes = regions().filter(c => /^[A-Z]{2}$/.test(c));
  $("lockTo").replaceChildren(new Option("自动", ""), ...codes.map(c => new Option(country(c) + " " + c, c)));
  $("lockTo").value = codes.includes(wanted) ? wanted : "";
}
$("order").oninput = () => lockOptions($("lockTo").value);
$("settings").onclick = () => {
  $("source").value = $("first").value;
  $("source").required = !state.configured;
  text("saved", state.configured ? "已保存" + (state.sourceKind === "file" ? "本地文件路径" : "HTTPS 订阅") + "，留空沿用原设置。" :
    "请使用包含 proxies 节点列表的 Clash YAML。");
  $("hours").value = state.refreshHours;
  $("order").value = state.regions.join(", ");
  lockOptions(state.locked);
  $("processes").value = state.processes.join("\n");
  $("port").value = state.mixedPort;
  $("daily").checked = state.dailyAuto;
  warn("formError", "");
  dialog.showModal();
};
$("cancel").onclick = $("close").onclick = () => dialog.close();
dialog.onclose = () => { $("source").value = ""; };
$("config").onsubmit = e => {
  e.preventDefault();
  act({action:"save",source:$("source").value.trim(),regions:regions(),locked:$("lockTo").value,
    processes:$("processes").value.split(/[\n,，]+/).map(s => s.trim()).filter(Boolean),
    refreshHours:$("hours").valueAsNumber,mixedPort:$("port").valueAsNumber,dailyAuto:$("daily").checked});
};
$("setup").onsubmit = e => {
  e.preventDefault();
  const {regions,locked,processes,refreshHours,mixedPort,dailyAuto} = state;
  act({action:"save",source:$("first").value.trim(),regions,locked,processes,refreshHours,mixedPort,dailyAuto});
};
poll();
