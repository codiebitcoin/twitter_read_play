// 轻量版 API helper：错误体 {error} 统一抛出，调用方 toast / 内联展示。
export async function api(path, opts = {}) {
  const headers = { 'Content-Type': 'application/json', ...(opts.headers || {}) };
  const res = await fetch(path, { ...opts, headers });
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    throw new Error(`接口返回异常 (HTTP ${res.status})`);
  }
  if (!res.ok || (data && data.error)) {
    throw new Error((data && data.error) || res.statusText || `HTTP ${res.status}`);
  }
  return data;
}

export const post = (path, body) => api(path, { method: 'POST', body: JSON.stringify(body || {}) });

export const del = (path) => api(path, { method: 'DELETE' });
