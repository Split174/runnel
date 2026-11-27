local fields={Password=true,UserName=true,URL=true,Notes=true,Title=true}
return {get=function(ctx,c,key)
  local path,field = key:match('^(.*)#([^#]+)$')
  if not path then path,field=key,'Password' end
  if path == '' or path:find('[%c]') or not fields[field] then ctx.fail('invalid','Expected KeePassXC entry path and optional supported #Attribute') end
  local pass
  if c.password_env then
    if not c.password_env:match('^[A-Za-z_][A-Za-z0-9_]*$') then ctx.fail('invalid','Invalid password_env variable name') end
    local v=ctx.env.get(c.password_env)
    if not v then ctx.fail('missing_setup','Configured KeePassXC password environment variable is unset') end
    pass=ctx.secret.wrap(v)
  else
    pass=ctx.prompt_secret('KeePassXC master password')
  end
  local plaintext=ctx.secret.reveal(pass)
  if plaintext:find('[\r\n%z]') then ctx.fail('invalid','Master password must be a single line') end
  local r=ctx.exec({'keepassxc-cli','show','--quiet','--attributes',field,'--',c.database,path},{stdin=plaintext..'\n',timeout=c.timeout})
  if r.exit_code ~= 0 then ctx.fail('unavailable','KeePassXC could not open the database or read the entry; check password and entry path') end
  return (r.stdout:gsub('\n$',''))
end}
