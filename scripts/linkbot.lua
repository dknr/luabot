-- linkbot: reply to messages containing a whitelisted link with an Open
-- Graph preview. All preview logic lives here; Go provides only generic
-- http/url/bot primitives.
--
-- NOTE: Shopify/go-lua's string library has no gmatch/gsub/match (pattern
-- matching is unimplemented), so this script uses only plain string.find
-- and string.sub scanning.

local ALLOWED = { "github.com", "x.com", "youtube.com", "youtu.be", "instagram.com", "news.ycombinator.com" }

local TRACKING = {
  utm = true, utm_source = true, utm_medium = true, utm_campaign = true,
  utm_term = true, utm_content = true, utm_id = true,
  fbclid = true, gclid = true, msclkid = true, yclid = true,
  mc_cid = true, mc_eid = true, igshid = true, igsh = true,
}
local X_TRACKING = { s = true, t = true }
-- YouTube share/mix params that do not identify the video itself.
local YT_TRACKING = { list = true, si = true, feature = true }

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

local function is_youtube(host)
  host = (host or ""):lower()
  return host == "youtube.com" or host == "youtu.be"
      or host:sub(-12) == ".youtube.com" or host:sub(-8) == ".youtu.be"
end

local function clean_url(raw)
  local parts = url.parse(raw)
  if not parts then return raw end
  local query = {}
  for key, vals in pairs(parts.query) do
    local k = key:lower()
    if not TRACKING[k]
       and not (is_x(parts.hostname) and X_TRACKING[k])
       and not (is_youtube(parts.hostname) and YT_TRACKING[k]) then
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

local function utf8_encode(n)
  if n < 0x80 then return string.char(n) end
  if n < 0x800 then
    return string.char(0xC0 + math.floor(n / 64), 0x80 + n % 64)
  end
  if n < 0x10000 then
    return string.char(0xE0 + math.floor(n / 4096), 0x80 + math.floor(n / 64) % 64, 0x80 + n % 64)
  end
  return string.char(0xF0 + math.floor(n / 262144), 0x80 + math.floor(n / 4096) % 64,
    0x80 + math.floor(n / 64) % 64, 0x80 + n % 64)
end

local function decode_numeric(s)
  local out, pos = {}, 1
  while true do
    local s0 = s:find("&#", pos, true)
    if not s0 then
      out[#out + 1] = s:sub(pos)
      return table.concat(out)
    end
    local close = s:find(";", s0 + 2, true)
    if not close or close - s0 > 8 then
      out[#out + 1] = s:sub(pos, s0 + 1) -- not an entity; keep "&#" literally
      pos = s0 + 2
    else
      local code = s:sub(s0 + 2, close - 1)
      local n
      if code:sub(1, 1) == "x" or code:sub(1, 1) == "X" then
        n = tonumber(code:sub(2), 16)
      else
        n = tonumber(code, 10)
      end
      if n then
        out[#out + 1] = s:sub(pos, s0 - 1)
        out[#out + 1] = utf8_encode(n)
      else
        out[#out + 1] = s:sub(pos, close) -- malformed; keep as-is
      end
      pos = close + 1
    end
  end
end

local function unescape(s)
  s = decode_numeric(s)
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
    if not s then break end
    local nxt = html:sub(e + 1, e + 1)
    if nxt == " " or nxt == "\t" or nxt == "\n" or nxt == "\r" then
      local close = html:find(">", e + 1, true)
      if not close then break end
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
        elseif key == "og:image:width" and not meta.image_width then
          meta.image_width = tonumber(content)
        elseif key == "og:image:height" and not meta.image_height then
          meta.image_height = tonumber(content)
        elseif key == "og:url" and not meta.url then
          meta.url = content
        elseif (key == "article:published_time" or key == "og:published_time") and not meta.published then
          meta.published = content
        end
      end
      pos = close + 1
    else
      pos = e + 1
    end
  end
  -- YouTube embeds uploadDate/lengthSeconds in page JSON, not meta tags.
  local function json_field(needle)
    local s = html:find(needle, 1, true)
    if not s then return nil end
    local start = s + #needle
    local stop = html:find('"', start, true)
    if not stop then return nil end
    return html:sub(start, stop - 1)
  end
  if not meta.published then
    meta.published = json_field('"uploadDate":"')
  end
  local secs = tonumber(json_field('"lengthSeconds":"'))
  if secs then
    meta.duration = math.floor(secs / 60) .. ":" .. string.format("%02d", secs % 60)
  end
  return meta
end

-- Hacker News item pages carry no og:* tags; the story lives in the
-- first "athing submission" row. Pull title, external URL, site, score,
-- author, timestamp, and comment count out of that markup. The first
-- <span class="age" ...> in the document belongs to the submission
-- (comments follow), so scanning from the titleline onward is enough.
local function extract_hn(html)
  local meta = {}
  local anchor = '<span class="titleline"><a href="'
  local s = html:find(anchor, 1, true)
  if not s then return meta end
  local pos = s + #anchor
  local q = html:find('"', pos, true)
  if not q then return meta end
  local href = html:sub(pos, q - 1)
  local gt = html:find('>', q, true)
  if not gt then return meta end
  local close = html:find('</a>', gt, true)
  if not close then return meta end
  local title = unescape(html:sub(gt + 1, close - 1))
  if title ~= '' then meta.title = title end
  if href:sub(1, 4) == 'http' then meta.url = href end

  local function text_after(needle, start, close_tag)
    local p = html:find(needle, start, true)
    if not p then return nil end
    local open = html:find('>', p, true)
    if not open then return nil end
    local c = html:find(close_tag, open, true)
    if not c then return nil end
    return html:sub(open + 1, c - 1)
  end

  local site = text_after('<span class="sitestr">', close, '</span>')
  if site and site ~= '' then meta.site = site end
  local score = text_after('<span class="score"', close, '</span>')
  if score and score ~= '' then meta.score = score end
  local author = text_after('by <a href="user?id=', close, '</a>')
  if author and author ~= '' then meta.author = author end
  local p = html:find('<span class="age" title="', close, true)
  if p then
    local start = p + #'<span class="age" title="'
    local q2 = html:find('"', start, true)
    if q2 then meta.published = html:sub(start, q2 - 1) end
  end
  local cpos = html:find('&nbsp;comments</a>', close, true)
  if cpos then
    local i = cpos - 1
    while i >= 1 and html:sub(i, i) >= '0' and html:sub(i, i) <= '9' do i = i - 1 end
    if i < cpos - 1 then meta.comments = tonumber(html:sub(i + 1, cpos - 1)) end
  end

  local bits = {}
  if meta.site then bits[#bits + 1] = meta.site end
  if meta.score then
    bits[#bits + 1] = meta.score .. (meta.author and (' by ' .. meta.author) or '')
  end
  if meta.comments then bits[#bits + 1] = meta.comments .. ' comments' end
  if #bits > 0 then meta.description = table.concat(bits, ' · ') end
  return meta
end

local function fetch_og(link)
  -- X only serves og:* tags to recognized link-unfurler user agents; a
  -- generic bot UA gets the bare JS app shell with no metadata. The
  -- Discordbot UA additionally includes the tweet text in og:description
  -- (facebookexternalhit leaves it empty). GitHub returns the same tags
  -- for either UA.
  local resp = http.get(link, {
    timeout = 10,
    max_bytes = 8 * 1024 * 1024, -- YouTube watch pages exceed 2 MiB
    allow_hosts = ALLOWED,
    headers = { ["User-Agent"] = "Discordbot/2.0" },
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
  local parsed = url.parse(link)
  local meta
  if parsed and parsed.hostname == "news.ycombinator.com" then
    meta = extract_hn(resp.body)
  else
    meta = extract_og(resp.body)
  end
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

local function nonempty(v)
  return v ~= nil and v ~= ""
end

-- Convert a civil date to days since 1970-01-01 (Howard Hinnant's algorithm).
local function days_from_civil(y, m, d)
  if m <= 2 then y = y - 1 end
  local era = math.floor(y / 400)
  local yoe = y - era * 400
  local mp = (m + 9) % 12
  local doy = math.floor((153 * mp + 2) / 5) + d - 1
  local doe = yoe * 365 + math.floor(yoe / 4) - math.floor(yoe / 100) + doy
  return era * 146097 + doe - 719468
end

-- Inverse of days_from_civil.
local function civil_from_days(z)
  z = z + 719468
  local era = math.floor(z / 146097)
  local doe = z - era * 146097
  local yoe = math.floor((doe - math.floor(doe / 1460) + math.floor(doe / 36524) - math.floor(doe / 146096)) / 365)
  local y = yoe + era * 400
  local doy = doe - (365 * yoe + math.floor(yoe / 4) - math.floor(yoe / 100))
  local mp = math.floor((5 * doy + 2) / 153)
  local d = doy - math.floor((153 * mp + 2) / 5) + 1
  local m = mp < 10 and mp + 3 or mp - 9
  if m <= 2 then y = y + 1 end
  return y, m, d
end

local function pad(n, w) return ("%0" .. w .. "d"):format(n) end

-- "2022-07-11T22:23:10.000Z" -> "2022-07-11 15:23 MST". Arizona observes
-- MST (UTC-7) year-round, no daylight saving. Accepts a trailing "Z" or
-- numeric offset ("-07:00"). Other shapes pass through.
local function format_timestamp(s)
  -- ISO 8601 "YYYY-MM-DDTHH:MM..." at fixed positions (no string patterns).
  if #s >= 16 and s:sub(5, 5) == "-" and s:sub(8, 8) == "-" and s:sub(11, 11) == "T" and s:sub(14, 14) == ":" then
    local y, m, d = tonumber(s:sub(1, 4)), tonumber(s:sub(6, 7)), tonumber(s:sub(9, 10))
    local hh, mm = tonumber(s:sub(12, 13)), tonumber(s:sub(15, 16))
    if y and m and d and hh and mm then
    local offset = 0
    if #s >= 25 and (s:sub(20, 20) == "+" or s:sub(20, 20) == "-") then
      local oh, om = tonumber(s:sub(21, 22)), tonumber(s:sub(24, 25))
      if oh and om then
        offset = oh * 60 + om
        if s:sub(20, 20) == "-" then offset = -offset end
      end
    end
    local minutes = days_from_civil(y, m, d) * 1440 + hh * 60 + mm - offset - 7 * 60
    local days = math.floor(minutes / 1440)
    local mins = minutes - days * 1440
    local yy, mm, dd = civil_from_days(days)
    return pad(yy, 4) .. "-" .. pad(mm, 2) .. "-" .. pad(dd, 2) .. " "
      .. pad(math.floor(mins / 60), 2) .. ":" .. pad(mins % 60, 2) .. " MST"
    end
  end
  return s
end

-- Fit thumbnails into a MAX_IMAGE_WIDTH x MAX_IMAGE_HEIGHT box, preserving
-- aspect ratio and never upscaling. Without known dimensions, set only
-- height (browsers/clients use it as a max-height, keeping natural ratio).
local MAX_IMAGE_WIDTH, MAX_IMAGE_HEIGHT = 400, 320

local function image_tag(meta)
  local attrs = ' src="' .. escape_html(meta.image) .. '"'
  local w, h = meta.image_width, meta.image_height
  if w and h and w > 0 and h > 0 then
    local scale = math.min(MAX_IMAGE_WIDTH / w, MAX_IMAGE_HEIGHT / h)
    if scale < 1 then
      w, h = math.floor(w * scale), math.floor(h * scale)
    end
    attrs = attrs .. ' width="' .. w .. '" height="' .. h .. '"'
  else
    attrs = attrs .. ' height="' .. MAX_IMAGE_HEIGHT .. '"'
  end
  return "<img" .. attrs .. ">"
end

local function format_preview(meta)
  local parts = {}
  if nonempty(meta.title) then
    parts[#parts + 1] = '<a href="' .. escape_html(meta.url or "") .. '">'
      .. escape_html(meta.title) .. "</a>"
  end
  if nonempty(meta.published) or nonempty(meta.duration) then
    local bits = {}
    if nonempty(meta.published) then bits[#bits + 1] = format_timestamp(meta.published) end
    if nonempty(meta.duration) then bits[#bits + 1] = meta.duration end
    parts[#parts + 1] = "<small>" .. escape_html(table.concat(bits,  " · " )) .. "</small>"
  end
  if nonempty(meta.description) then
    parts[#parts + 1] = "<blockquote>" .. escape_html(meta.description) .. "</blockquote>"
  end
  if nonempty(meta.image) then
    parts[#parts + 1] = image_tag(meta)
  end
  return table.concat(parts, "\n")
end

local function meta_line(meta)
  local bits = {}
  if nonempty(meta.published) then bits[#bits + 1] = format_timestamp(meta.published) end
  if nonempty(meta.duration) then bits[#bits + 1] = meta.duration end
  if #bits > 0 then return table.concat(bits,  " · " ) end
  return nil
end

local function plain_preview(meta)
  local parts = {}
  if nonempty(meta.title) then parts[#parts + 1] = meta.title end
  local line = meta_line(meta)
  if line then parts[#parts + 1] = line end
  if nonempty(meta.description) then parts[#parts + 1] = meta.description end
  if nonempty(meta.url) then parts[#parts + 1] = meta.url end
  return table.concat(parts, "\n")
end

local function image_name(raw)
  local parts = url.parse(raw)
  if not parts then return "image", "image/jpeg" end
  local ext
  local last_slash, pos = 0, 1
  while true do
    local s = parts.path:find("/", pos, true)
    if not s then break end
    last_slash, pos = s, s + 1
  end
  local dot = nil
  pos = last_slash + 1
  while true do
    local s = parts.path:find(".", pos, true)
    if not s then break end
    dot, pos = s, s + 1
  end
  if dot then ext = parts.path:sub(dot + 1) end
  if not ext and parts.query and parts.query.format then
    ext = parts.query.format[1]
  end
  ext = (ext or "jpg"):lower()
  local types = { webp = "image/webp", jpg = "image/jpeg", jpeg = "image/jpeg",
                  png = "image/png", gif = "image/gif" }
  local ctype = types[ext] or "image/jpeg"
  if ext == "jpg" or ext == "jpeg" then ext = "jpg" end
  return "image." .. ext, ctype
end

-- Fetch og:image, measure it, and upload it to the homeserver. Returns
-- mxc, filename, content_type, width, height; mxc is nil when the upload
-- fails (caller then falls back to a hotlinked <img>), but width/height
-- are still returned when the fetch succeeded.
local function prepare_image(image_url)
  local resp = http.get(image_url, {
    timeout = 10,
    max_bytes = 5 * 1024 * 1024,
    headers = { ["User-Agent"] = "Discordbot/2.0" },
  })
  if not resp or resp.status ~= 200 or resp.body == "" then
    log.debug("linkbot: image fetch failed for", image_url)
    return nil
  end
  -- Uploads are resized to an 800x800 fit box (no-op when already small),
  -- so previews do not put multi-megabyte originals in the media store.
  -- Dimensions are measured on the bytes actually uploaded.
  local body, ctype = resp.body, nil
  local resized, rtype = image.resize(resp.body, 800, 800)
  if resized then body, ctype = resized, rtype end
  local dims = image.dimensions(body)
  local w, h
  if dims then w, h = dims.width, dims.height end
  local filename
  if ctype then
    local ext = "jpg"
    if ctype == "image/png" then ext = "png"
    elseif ctype == "image/gif" then ext = "gif" end
    filename = "image." .. ext
  else
    filename, ctype = image_name(image_url)
  end
  local mxc, err = bot.upload(body, filename, ctype)
  if not mxc then
    log.debug("linkbot: image upload failed:", err)
    return nil, nil, nil, w, h
  end
  return mxc, filename, ctype, w, h
end

on_message(function(evt)
  local link = first_allowed_link(evt.body)
  if not link then return end
  local meta = fetch_og(link)
  if not meta then return end
  if nonempty(meta.image) then
    local mxc, _, _, w, h = prepare_image(meta.image)
    if w then meta.image_width, meta.image_height = w, h end
    if mxc then meta.image = mxc end -- embed inline via mxc://, one message
  end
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
