-- linkbot: reply to messages containing a whitelisted link with an Open
-- Graph preview. All preview logic lives here; Go provides only generic
-- http/url/bot primitives.
--
-- NOTE: Shopify/go-lua's string library has no gmatch/gsub/match (pattern
-- matching is unimplemented), so this script uses only plain string.find
-- and string.sub scanning.

local ALLOWED = { "github.com", "x.com" }

local TRACKING = {
  utm = true, utm_source = true, utm_medium = true, utm_campaign = true,
  utm_term = true, utm_content = true, utm_id = true,
  fbclid = true, gclid = true, msclkid = true, yclid = true,
  mc_cid = true, mc_eid = true, igshid = true, igsh = true,
}
local X_TRACKING = { s = true, t = true }

local function is_allowed(host)
  host = (host or ""):lower()
  for _, d in ipairs(ALLOWED) do
    if host == d or host:sub(-#d - 1) == "." .. d then
      return true
    end
  end
  return false
end

local function is_x(host)
  host = (host or ""):lower()
  return host == "x.com" or host:sub(-6) == ".x.com"
end

local function clean_url(raw)
  local parts = url.parse(raw)
  if not parts then return raw end
  local query = {}
  for key, vals in pairs(parts.query) do
    local k = key:lower()
    if not TRACKING[k] and not (is_x(parts.hostname) and X_TRACKING[k]) then
      query[key] = vals
    end
  end
  parts.query = query
  return url.build(parts)
end

local function first_allowed_link(body)
  local pos = 1
  while true do
    local s, e = body:find("http", pos, true)
    if not s then return nil end
    if body:sub(e + 2, e + 4) == "://" then
      -- Scan to the end of the token: whitespace or "<" terminates a URL.
      local stop = e + 5
      while stop <= #body do
        local c = body:sub(stop, stop)
        if c == " " or c == "\t" or c == "\n" or c == "\r" or c == "<" then break end
        stop = stop + 1
      end
      local match = body:sub(s, stop - 1)
      -- Drop sentence punctuation commonly glued to a URL.
      while #match > 1 do
        local last = match:sub(-1)
        if last == ")" or last == ">" or last == "," or last == "."
           or last == ";" or last == ":" or last == "!" or last == "?" then
          match = match:sub(1, -2)
        else
          break
        end
      end
      local u = url.parse(match)
      if u and (u.scheme == "http" or u.scheme == "https") and is_allowed(u.hostname) then
        return match
      end
      pos = stop
    else
      pos = e + 1
    end
  end
end

local function replace_plain(s, needle, repl)
  local out, pos = {}, 1
  while true do
    local s0, e0 = s:find(needle, pos, true)
    if not s0 then
      out[#out + 1] = s:sub(pos)
      return table.concat(out)
    end
    out[#out + 1] = s:sub(pos, s0 - 1)
    out[#out + 1] = repl
    pos = e0 + 1
  end
end

local function unescape(s)
  -- Decode specific entities first, &amp; last, so "&amp;lt;" becomes
  -- "&lt;" (one level) rather than "<".
  s = replace_plain(s, "&#39;", "'")
  s = replace_plain(s, "&lt;", "<")
  s = replace_plain(s, "&gt;", ">")
  s = replace_plain(s, "&quot;", '"')
  s = replace_plain(s, "&apos;", "'")
  s = replace_plain(s, "&amp;", "&")
  return s
end

local function attr(tag, name)
  local pos = tag:find(name, 1, true)
  if not pos then return nil end
  pos = pos + #name
  while pos <= #tag and (tag:sub(pos, pos) == " " or tag:sub(pos, pos) == "\t") do
    pos = pos + 1
  end
  if tag:sub(pos, pos) ~= "=" then return nil end
  pos = pos + 1
  while pos <= #tag and (tag:sub(pos, pos) == " " or tag:sub(pos, pos) == "\t") do
    pos = pos + 1
  end
  local quote = tag:sub(pos, pos)
  if quote ~= '"' and quote ~= "'" then return nil end
  local close = tag:find(quote, pos + 1, true)
  if not close then return nil end
  return tag:sub(pos + 1, close - 1)
end

local function extract_og(html)
  local meta = {}
  local pos = 1
  while true do
    local s, e = html:find("<meta", pos, true)
    if not s then return meta end
    local nxt = html:sub(e + 1, e + 1)
    if nxt == " " or nxt == "\t" or nxt == "\n" or nxt == "\r" then
      local close = html:find(">", e + 1, true)
      if not close then return meta end
      local tag = html:sub(s, close - 1)
      local key = attr(tag, "property") or attr(tag, "name")
      local content = attr(tag, "content")
      if key and content then
        key = key:lower()
        content = unescape(content)
        if key == "og:title" and not meta.title then
          meta.title = content
        elseif key == "og:description" and not meta.description then
          meta.description = content
        elseif key == "og:image" and not meta.image then
          meta.image = content
        elseif key == "og:url" and not meta.url then
          meta.url = content
        end
      end
      pos = close + 1
    else
      pos = e + 1
    end
  end
end

local function fetch_og(link)
  local resp = http.get(link, {
    timeout = 10,
    max_bytes = 2 * 1024 * 1024,
    allow_hosts = ALLOWED,
  })
  if not resp then
    log.debug("linkbot: fetch failed for", link)
    return nil
  end
  if resp.status ~= 200 then
    log.debug("linkbot: status", resp.status, "for", link)
    return nil
  end
  -- Defense in depth: Go already rejects redirects leaving allow_hosts,
  -- but never preview a final URL that is not whitelisted.
  local final = url.parse(resp.final_url or "")
  if not final or not is_allowed(final.hostname) then
    return nil
  end
  local meta = extract_og(resp.body)
  if not meta.url then meta.url = resp.final_url or link end
  meta.url = clean_url(meta.url)
  return meta
end

local function escape_html(s)
  local out = {}
  for i = 1, #s do
    local c = s:sub(i, i)
    if c == "&" then out[#out + 1] = "&amp;"
    elseif c == "<" then out[#out + 1] = "&lt;"
    elseif c == ">" then out[#out + 1] = "&gt;"
    elseif c == '"' then out[#out + 1] = "&quot;"
    elseif c == "'" then out[#out + 1] = "&#39;"
    else out[#out + 1] = c end
  end
  return table.concat(out)
end

local function format_preview(meta)
  local parts = {}
  if meta.title then
    parts[#parts + 1] = '<a href="' .. escape_html(meta.url or "") .. '">'
      .. escape_html(meta.title) .. "</a>"
  end
  if meta.description then
    parts[#parts + 1] = "<blockquote>" .. escape_html(meta.description) .. "</blockquote>"
  end
  return table.concat(parts, "\n")
end

local function plain_preview(meta)
  local parts = {}
  if meta.title then parts[#parts + 1] = meta.title end
  if meta.description then parts[#parts + 1] = meta.description end
  if meta.url then parts[#parts + 1] = meta.url end
  return table.concat(parts, "\n")
end

on_message(function(evt)
  local link = first_allowed_link(evt.body)
  if not link then return end
  local meta = fetch_og(link)
  if not meta then return end
  local body = plain_preview(meta)
  local formatted = format_preview(meta)
  if body == "" then return end
  bot.reply(evt, {
    body = body,
    formatted_body = formatted,
    format = "html",
    msg_type = "notice",
  })
end)
