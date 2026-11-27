local function host_ok(s) return s:match('^[A-Za-z0-9][A-Za-z0-9%.%-_]*$') or (s:find(':',1,true) and s:match('^[a-fA-F0-9:]+$')) end
local function validate(ctx,i)
  if not host_ok(i.host) or (i.user and not i.user:match('^[A-Za-z0-9_][A-Za-z0-9_.%-]*$')) then ctx.fail('invalid','Invalid SSH host or user') end
  if i.port and (i.port<1 or i.port>65535) then ctx.fail('invalid','Invalid SSH port') end
  if i.proxy_jump and (not i.proxy_jump:match('^[A-Za-z0-9][A-Za-z0-9_.:@,%-%[%]]*$') or i.proxy_jump:find('%%')) then ctx.fail('invalid','Invalid ProxyJump specification') end
  if i.key_file and i.private_key then ctx.fail('invalid','Select either key_file or private_key') end
end
local function config_quote(s)
  if s:find('[%c%%]') then error('Unsupported characters in known_hosts path',0) end
  return '"'..s:gsub('\\','\\\\'):gsub('"','\\"')..'"'
end
local function with_identity(ctx,i,f)
  validate(ctx,i)
  if i.key_file and not ctx.fs.exists(i.key_file) then ctx.fail('missing_setup','SSH identity file not found') end
  if i.known_hosts and not ctx.fs.exists(i.known_hosts) then ctx.fail('missing_setup','SSH known_hosts file not found') end
  return ctx.fs.with_temp(function(dir)
    -- OpenSSH propagates -F to its implicit ProxyJump subprocess. Put the
    -- strict policy before user/system includes, since OpenSSH uses the first
    -- obtained value for these options. CLI flags also enforce it on the target.
    i.policy=dir..'/ssh_config'
    ctx.fs.write(i.policy, 'Host *\n StrictHostKeyChecking yes\n VerifyHostKeyDNS no\n KnownHostsCommand none\n UpdateHostKeys no\n BatchMode yes\n ForwardAgent no\n PermitLocalCommand no\n ControlMaster no\n ControlPath none\nHost *\n Include ~/.ssh/config\nHost *\n Include /etc/ssh/ssh_config\n')
    local path=i.key_file
    if i.private_key then
      path=dir..'/key';local key=ctx.secret.reveal(i.private_key)
      if key:sub(-1)~='\n' then key=key..'\n' end
      ctx.fs.write(path,key)
    end
    return f(path)
  end)
end
local function args(tool,i,identity)
  local a={tool,'-F',i.policy,'-o','BatchMode=yes','-o','StrictHostKeyChecking=yes','-o','VerifyHostKeyDNS=no','-o','KnownHostsCommand=none','-o','UpdateHostKeys=no','-o','ForwardAgent=no','-o','ClearAllForwardings=yes','-o','PermitLocalCommand=no','-o','ControlMaster=no','-o','ControlPath=none','-o','RequestTTY=no'}
  local function pair(k,v) table.insert(a,k);table.insert(a,v) end
  if i.port then pair(tool=='ssh' and '-p' or '-P', tostring(i.port)) end
  if i.known_hosts then pair('-o','UserKnownHostsFile='..config_quote(i.known_hosts));pair('-o','GlobalKnownHostsFile=/dev/null') end
  if i.proxy_jump then pair('-J',i.proxy_jump) end
  if identity then pair('-i',identity);pair('-o','IdentitiesOnly=yes') end
  if tool=='ssh' then table.insert(a,'-T') end
  if tool=='scp' then table.insert(a,'-s') end -- Never fall back to the legacy shell-based SCP protocol.
  if tool=='sftp' then pair('-b','-') end
  table.insert(a,'--')
  return a
end
local function dest(i,brackets)
  local h=i.host
  if brackets and h:find(':',1,true) then h='['..h..']' end
  return (i.user and i.user..'@' or '')..h
end
local function remote_path(ctx,i)
  local p=i.remote_path
  if #p<2 or p:sub(1,1)~='/' or p:sub(-1)=='/' or p:find('[%c*?%[%]\\]') or p:find('//',1,true) then ctx.fail('invalid','Remote file must be an absolute POSIX path without control or glob characters') end
  for part in p:gmatch('[^/]+') do if part=='.' or part=='..' then ctx.fail('invalid','Dot segments in remote paths are unsupported') end end
  return p
end
local function shell(s) return "'"..s:gsub("'","'\\''").."'" end
local function batch(s) return '"'..s:gsub('\\','\\\\'):gsub('"','\\"')..'"' end
local function ssh(ctx,i,k,command)
  local a=args('ssh',i,k);table.insert(a,dest(i,false));table.insert(a,command)
  local r=ctx.exec(a,{timeout=i.timeout})
  if r.exit_code==255 then ctx.fail('unavailable','SSH connection or authentication failed; verify known_hosts fingerprint, key or agent, and reachability') end
  return r
end
local function okay(ctx,r,what)
  if r.exit_code~=0 then ctx.fail('unavailable',what..' failed (exit '..r.exit_code..'); check verified host key, permissions and server support') end
end
local function sftp(ctx,i,k,command)
  local a=args('sftp',i,k);table.insert(a,dest(i,true))
  okay(ctx,ctx.exec(a,{stdin=command..'\n',timeout=i.timeout}),'SFTP transfer')
end
local function check_limit(ctx,i) if i.max_bytes<1 or i.max_bytes>33554432 then ctx.fail('invalid','max_bytes must be between 1 and 33554432') end end
return {actions={
  exec=function(ctx,i) return with_identity(ctx,i,function(k)
    if i.command=='' or i.command:find('%z') then ctx.fail('invalid','Empty or malformed remote command') end
    local r=ssh(ctx,i,k,i.command)
    return {outputs=r,summary='SSH exit '..r.exit_code}
  end) end,
  upload=function(ctx,i) local path=remote_path(ctx,i);return with_identity(ctx,i,function(k)
    local a=args('scp',i,k);table.insert(a,i.source);table.insert(a,dest(i,true)..':'..path)
    okay(ctx,ctx.exec(a,{timeout=i.timeout}),'SCP upload');return {outputs={uploaded=true},summary='File uploaded'}
  end) end,
  read_file=function(ctx,i) local p=remote_path(ctx,i);check_limit(ctx,i);return with_identity(ctx,i,function(k)
    local n=ssh(ctx,i,k,'test -f '..shell(p)..' && wc -c < '..shell(p));okay(ctx,n,'Remote file size check')
    if not tonumber(n.stdout) or tonumber(n.stdout)>i.max_bytes then ctx.fail('invalid','Remote file exceeds max_bytes') end
    return ctx.fs.with_temp(function(dir)
      local local_path=dir..'/input';sftp(ctx,i,k,'get '..batch(p)..' '..batch(local_path));local data=ctx.fs.read(local_path,i.max_bytes)
      local out=i.sensitive and {secret_body=ctx.secret.wrap(data)} or {body=data}
      return {outputs=out,summary='Remote file read'}
    end)
  end) end,
  write_file_atomic=function(ctx,i) local p=remote_path(ctx,i);check_limit(ctx,i);return with_identity(ctx,i,function(k)
    if (i.body==nil)==(i.secret_body==nil) then ctx.fail('invalid','Supply exactly one of body or secret_body') end
    local data=i.body or ctx.secret.reveal(i.secret_body)
    if #data>i.max_bytes then ctx.fail('invalid','File exceeds max_bytes') end
    local parent=p:match('^(.*)/[^/]+$')
    local base=parent..'/.runnel-'
    local stage=ssh(ctx,i,k,'test -f '..shell(p)..' && test ! -L '..shell(p)..' && umask 077 && mktemp -- '..shell(base..'XXXXXXXXXXXX'))
    okay(ctx,stage,'Create remote staging file (requires existing regular file and GNU utilities)')
    local tmp=stage.stdout:gsub('\n$','')
    if tmp:sub(1,#base)~=base or not tmp:sub(#base+1):match('^[A-Za-z0-9]+$') or #tmp~=#base+12 then ctx.fail('unavailable','Unexpected remote staging path') end
    local ok,res=pcall(function() return ctx.fs.with_temp(function(dir)
      local local_path=dir..'/output';ctx.fs.write(local_path,data);sftp(ctx,i,k,'put '..batch(local_path)..' '..batch(tmp))
      local q,t=shell(p),shell(tmp)
      local cmd='test -f '..q..' && test ! -L '..q..' && test -f '..t..' && test ! -L '..t..' && chmod --reference='..q..' -- '..t..' && /bin/mv -fT -- '..t..' '..q
      okay(ctx,ssh(ctx,i,k,cmd),'Atomic file replacement');return {outputs={written=true},summary='Remote file replaced'}
    end) end)
    if not ok then pcall(ssh,ctx,i,k,'rm -f -- '..shell(tmp));error(res,0) end
    return res
  end) end
}}
