-- gork.lua: mention-driven chat against an OpenAI-compatible
-- /chat/completions endpoint, with per-room conversation history.
--
-- Config lives under "luabot": { "gork": ... } in config.json:
--   llm:  base_url, api_key, model, max_history, history_timeout,
--         reasoning_effort (omit/"" to skip), max_tokens (0 to skip)
--   gork: system_prompt, mention (defaults to bot.user_id), markdown
--         (defaults to true)
--
-- LLM calls run on bot.defer, so a slow model never stalls the sync loop.

local function cfg_get(t, key, default)
  if type(t) == "table" and t[key] ~= nil then return t[key] end
  return default
end

local llm_cfg = cfg_get(config, "llm", {})
local gork_cfg = cfg_get(config, "gork", {})

local BASE_URL = cfg_get(llm_cfg, "base_url", "http://localhost:8080")
local API_KEY = cfg_get(llm_cfg, "api_key", "")
local MODEL = cfg_get(llm_cfg, "model", "llama-3.2-3b-instruct")
local MAX_HISTORY = cfg_get(llm_cfg, "max_history", 100)
local HISTORY_TIMEOUT = cfg_get(llm_cfg, "history_timeout", "15m")
local REASONING_EFFORT = cfg_get(llm_cfg, "reasoning_effort", "low")
local MAX_TOKENS = cfg_get(llm_cfg, "max_tokens", 2048)
local SYSTEM_PROMPT = cfg_get(gork_cfg, "system_prompt",
  "You are gork, a witty troglodyte. Prefer brief, poignant responses.")
local MENTION = cfg_get(gork_cfg, "mention", bot.user_id)
local MARKDOWN = cfg_get(gork_cfg, "markdown", true)

-- parse_duration turns "15m", "90s", "24h" (or a bare number of seconds)
-- into seconds. Returns nil on anything unparseable.
-- ltrim strips leading whitespace (string.match is unavailable).
local function ltrim(s)
  local i = 1
  while i <= #s do
    local c = s:sub(i, i)
    if c == " " or c == "\t" or c == "\n" or c == "\r" then
      i = i + 1
    else
      break
    end
  end
  return s:sub(i)
end

local function parse_duration(s)
  if type(s) == "number" then return s end
  if type(s) ~= "string" then return nil end
  local unit, numpart = "", s
  local last = s:sub(-1)
  if last == "m" or last == "h" or last == "d" or last == "s" then
    unit, numpart = last, s:sub(1, -2)
  end
  local n = tonumber(numpart)
  if not n then return nil end
  if unit == "m" then return n * 60
  elseif unit == "h" then return n * 3600
  elseif unit == "d" then return n * 86400
  else return n end
end

local TIMEOUT_MS = (parse_duration(HISTORY_TIMEOUT) or 900) * 1000

----------------------------------------------------------------------
-- Mention detection (port of gorkbot's word-boundary matching).
----------------------------------------------------------------------

local function is_word_char(c)
  return c == "_" or (c >= "0" and c <= "9") or (c >= "a" and c <= "z")
    or (c >= "A" and c <= "Z")
end

local function at_boundary(content, pos, needle)
  local after = pos + #needle
  return after > #content or not is_word_char(content:sub(after, after))
end

-- Returns the start index of needle at a word boundary, or nil.
local function find_at_boundary(content, needle)
  local offset = 1
  while true do
    local s = content:find(needle, offset, true)
    if not s then return nil end
    if at_boundary(content, s, needle) then return s end
    offset = s + 1
  end
end

local function short_form(mention)
  local i = mention:find(":", 1, true)
  if i and i > 1 then return mention:sub(1, i - 1) end
  return nil
end

local function has_mention(content, mention)
  if mention == "" or content == "" then return false end
  if find_at_boundary(content, mention) then return true end
  local short = short_form(mention)
  return short ~= nil and find_at_boundary(content, short) ~= nil
end

-- Text after the mention, or "" if the mention is absent at a boundary.
local function extract_prompt(content, mention)
  if mention == "" then return content end
  local s = find_at_boundary(content, mention)
  if s then return ltrim(content:sub(s + #mention)) end
  local short = short_form(mention)
  if short and not find_at_boundary(content, mention) then
    local s2 = find_at_boundary(content, short)
    if s2 then return ltrim(content:sub(s2 + #short)) end
  end
  return ""
end

local function has_html_mention(html_body, mention)
  if html_body == "" or mention == "" then return false end
  return html_body:find("matrix.to/#/" .. mention, 1, true) ~= nil
end

-- Text after the mention anchor in an HTML body, tags stripped.
local function extract_html_prompt(html_body, mention)
  if html_body == "" or mention == "" then return "" end
  local href = html_body:find("matrix.to/#/" .. mention, 1, true)
  if not href then return "" end
  local close = html_body:find("</a>", href, true)
  if not close then return "" end
  local text = html_body:sub(close + 4)
  local out = {}
  local i = 1
  while i <= #text do
    local lt = text:find("<", i, true)
    if not lt then
      out[#out + 1] = text:sub(i)
      break
    end
    if lt > i then out[#out + 1] = text:sub(i, lt - 1) end
    local gt = text:find(">", lt, true)
    if not gt then break end
    i = gt + 1
  end
  local text = ltrim(table.concat(out))
  if text:sub(1, 1) == ":" then text = ltrim(text:sub(2)) end
  return text
end

----------------------------------------------------------------------
-- Per-room history. Timed by event timestamps (ms), never a wall clock,
-- so a script reload simply starts fresh.
----------------------------------------------------------------------

local histories = {}

local function get_history(room_id, now_ms)
  local h = histories[room_id]
  if not h then
    h = { messages = {}, last = now_ms }
    histories[room_id] = h
  end
  if now_ms - h.last > TIMEOUT_MS then
    h.messages = {}
  end
  h.last = now_ms
  return h
end

local function add_history(room_id, role, content, now_ms)
  local h = get_history(room_id, now_ms)
  h.messages[#h.messages + 1] = { role = role, content = content }
  while #h.messages > MAX_HISTORY do
    table.remove(h.messages, 1)
  end
end

----------------------------------------------------------------------
-- LLM call.
----------------------------------------------------------------------

local function call_llm(history)
  local messages = {}
  if SYSTEM_PROMPT ~= "" then
    messages[#messages + 1] = { role = "system", content = SYSTEM_PROMPT }
  end
  for _, m in ipairs(history) do
    messages[#messages + 1] = m
  end
  local req = { model = MODEL, messages = messages }
  if REASONING_EFFORT ~= "" then req.reasoning_effort = REASONING_EFFORT end
  if MAX_TOKENS and MAX_TOKENS > 0 then req.max_tokens = MAX_TOKENS end

  local headers = { ["Content-Type"] = "application/json" }
  if API_KEY ~= "" then headers["Authorization"] = "Bearer " .. API_KEY end

  local resp, err = http.post(BASE_URL .. "/chat/completions",
    json.encode(req),
    { timeout = 120, headers = headers })
  if not resp then return nil, err end
  if resp.status ~= 200 then
    return nil, "LLM status " .. tostring(resp.status) .. ": " .. resp.body:sub(1, 512)
  end
  local decoded, derr = json.decode(resp.body)
  if not decoded then return nil, "LLM decode error: " .. tostring(derr) end
  local choice = decoded.choices and decoded.choices[1]
  local content = choice and choice.message and choice.message.content
  if type(content) ~= "string" or content == "" then
    return nil, "LLM returned no content"
  end
  return ltrim(content), nil
end

local function answer(room_id, now_ms)
  bot.typing(room_id, true, 30)
  local content, err = call_llm(get_history(room_id, now_ms).messages)
  bot.typing(room_id, false)
  if not content then
    log.error("gork: LLM call failed:", err)
    bot.send(room_id, "gork fail. try again later.")
    return
  end
  add_history(room_id, "assistant", content, now_ms)
  local opts = { body = content }
  if MARKDOWN then
    local html = markdown.render(content)
    if html ~= "" then
      opts.formatted_body = html
      opts.format = "html"
    end
  end
  bot.send(room_id, opts)
end

on_message(function(evt)
  if evt.sender == bot.user_id then return end
  if evt.body == "" and evt.formatted_body == "" then return end

  add_history(evt.room_id, "user", evt.sender .. ": " .. evt.body, evt.timestamp)

  local mentioned = has_html_mention(evt.formatted_body, MENTION)
    or has_mention(evt.body, MENTION)
  if not mentioned then return end

  local room_id, now_ms = evt.room_id, evt.timestamp
  bot.defer(function() answer(room_id, now_ms) end, evt)
end)
