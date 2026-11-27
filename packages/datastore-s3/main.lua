local function connection(ctx,c,fn)
  if not c.bucket:match('^[a-z0-9][a-z0-9.-]+[a-z0-9]$') or #c.bucket>63 then ctx.fail('invalid','Invalid S3 bucket name') end
  if not c.prefix:match('^[%w_%-][%w_%-./]*$') or c.prefix:find('..',1,true) or c.prefix:find('//',1,true) or #c.prefix>200 then ctx.fail('invalid','Use a unique nonempty S3 project prefix') end
  if c.endpoint and not c.endpoint:match('^https?://[%w%.:%-%[%]]+/?$') then ctx.fail('invalid','S3 endpoint must be an HTTP(S) origin without credentials or query') end
  return ctx.fs.with_temp(function(dir)
    local env={AWS_PAGER='',AWS_CLI_AUTO_PROMPT='off',AWS_MAX_ATTEMPTS='1'}
    if c.access_key_id then env.AWS_ACCESS_KEY_ID=c.access_key_id end
    if c.secret_access_key then env.AWS_SECRET_ACCESS_KEY=c.secret_access_key end
    if c.session_token then env.AWS_SESSION_TOKEN=c.session_token end
    if c.path_style then
      local path=ctx.env.get('AWS_CONFIG_FILE')
      if not path then local home=ctx.env.get('HOME');if home then path=home..'/.aws/config' end end
      local config=dir..'/config'
      if path and ctx.fs.exists(path) then ctx.fs.write(config,ctx.fs.read(path)) else ctx.fs.write(config,'') end
      env.AWS_CONFIG_FILE=config
      local profile=ctx.env.get('AWS_PROFILE') or ctx.env.get('AWS_DEFAULT_PROFILE') or 'default'
      local r=ctx.exec({'aws','configure','set','s3.addressing_style','path','--profile',profile},{env=env,timeout=c.timeout})
      if r.exit_code~=0 then ctx.fail('unavailable','Could not configure the AWS CLI path-style profile') end
    end
    local function run(args,write,stdin)
      local a={'aws','--no-cli-pager','--region',c.region}
      if c.endpoint then table.insert(a,'--endpoint-url'); table.insert(a,c.endpoint) end
      for _,x in ipairs(args) do table.insert(a,x) end
      local ok,r=pcall(ctx.exec,a,{env=env,timeout=c.timeout,max_output=ctx.max_object_bytes+1048576,stdin=stdin})
      if not ok then
        if write then ctx.fail('uncertain_write','AWS command failed or timed out; the write may have occurred. Inspect remote state before retrying') end
        error(r,0)
      end
      return r
    end
    return fn(run,c.prefix:gsub('/+$','')..'/',dir)
  end)
end
-- The reserved suffix sorts before every allowed key byte. This lets MinIO
-- list parent and child objects without file/directory collisions.
local function physical(key) return key..'!' end
local function check(ctx,r,write)
  if r.exit_code~=0 then
    for _,reason in ipairs({'(403)','AccessDenied','InvalidAccessKeyId','SignatureDoesNotMatch','ExpiredToken','InvalidToken','Unable to locate credentials'}) do
      if r.stderr:find(reason,1,true) then ctx.fail('access_denied','S3 denied access or credentials are unavailable; check credentials and bucket permissions') end
    end
    if write then ctx.fail('uncertain_write','AWS CLI write failed; verify the object and endpoint before retrying') end
    ctx.fail('unavailable','S3 operation failed; check bucket, endpoint, credentials, region and permissions')
  end
end
return {
  get=function(ctx,c,key) return connection(ctx,c,function(run,p,dir)
    local object=p..physical(key)
    local head=run({'s3api','head-object','--bucket',c.bucket,'--key',object,'--output','json'})
    if head.exit_code~=0 and (head.stderr:find('(404)',1,true) or head.stderr:find('(NoSuchKey)',1,true)) then
      -- HEAD alone cannot distinguish a missing object from a missing bucket.
      check(ctx,run({'s3api','list-objects-v2','--bucket',c.bucket,'--prefix',object,'--max-keys','1','--no-paginate','--output','json'}),false)
      return nil
    end
    check(ctx,head,false)
    local meta=ctx.json.decode(head.stdout)
    if not meta.ContentLength or meta.ContentLength>ctx.max_object_bytes then ctx.fail('invalid','S3 object exceeds configured size limit') end
    local a={'s3api','get-object','--bucket',c.bucket,'--key',object,'--output','json'}
    if meta.ETag then table.insert(a,'--if-match');table.insert(a,meta.ETag) end
    table.insert(a,dir..'/object')
    local r=run(a)
    if r.exit_code~=0 and r.stderr:find('(NoSuchKey)',1,true) then return nil end
    check(ctx,r,false)
    return {data=ctx.fs.read(dir..'/object',ctx.max_object_bytes),revision=meta.ETag}
  end) end,
  put=function(ctx,c,key,data,o)
    if next(o) then ctx.fail('unsupported','Conditional writes are not supported') end
    return connection(ctx,c,function(run,p)
      check(ctx,run({'s3','cp','-','s3://'..c.bucket..'/'..p..physical(key),'--only-show-errors','--expected-size',tostring(#data)},true,data),true)
      return {}
    end)
  end,
  delete=function(ctx,c,key,o)
    if next(o) then ctx.fail('unsupported','Conditional deletes are not supported') end
    return connection(ctx,c,function(run,p)
      check(ctx,run({'s3api','delete-object','--bucket',c.bucket,'--key',p..physical(key)},true),true)
      return true
    end)
  end,
  list=function(ctx,c,prefix,cursor,limit) return connection(ctx,c,function(run,p)
    local a={'s3api','list-objects-v2','--bucket',c.bucket,'--prefix',p..prefix,'--max-keys',tostring(limit),'--no-paginate','--output','json'}
    if cursor~='' then table.insert(a,'--continuation-token'); table.insert(a,cursor) end
    local r=run(a);check(ctx,r,false)
    local m=ctx.json.decode(r.stdout); local keys=ctx.array()
    if m.Contents and m.Contents~=ctx.null then
      for _,o in ipairs(m.Contents) do
        if o.Key:sub(-1)=='!' then table.insert(keys,o.Key:sub(#p+1,-2)) end
      end
    end
    return {keys=keys,cursor=m.NextContinuationToken}
  end) end
}
