<?php
require '/var/www/html/vendor/autoload.php';$app=require '/var/www/html/bootstrap/app.php';$app->make(Illuminate\Contracts\Console\Kernel::class)->bootstrap();
config(['database.default'=>'sqlite','database.connections.sqlite'=>['driver'=>'sqlite','database'=>':memory:','prefix'=>''],'cache.default'=>'array',
 'services.sms.provider'=>'zamtel','services.sms.dry_run'=>false,'services.zamtel.api_key'=>'fixture','services.zamtel.base_url'=>'https://fixture.invalid','services.zamtel.sender_id'=>'MightyFin']);
require __DIR__.'/ResultSmsEndpoint.php';
$m=require '/var/www/html/database/migrations/2026_07_12_000001_create_sms_messages_table.php';
$m->up();
Carbon\Carbon::setTestNow(Carbon\Carbon::parse('2026-12-10T09:30:00Z'));
class FixtureResultSender extends App\Services\SmsSender {
 public array $sent=[];public bool $accept=true;public bool $throws=false;
 public function send(string $phone,string $message):bool {$this->sent[]=[$phone,$message];if($this->throws)throw new RuntimeException('fixture only');return $this->accept;}
}
$sender=new FixtureResultSender;$endpoint=new MightyFin\Ussd\ResultSmsEndpoint;$checks=0;
function check($ok,$label){global $checks;if(!$ok)throw new RuntimeException('FAILED: '.$label);$checks++;}
function smsCall($fields=[]){global $sender,$endpoint;
 $v=array_merge(['phone'=>'260970000002','external_reference'=>'USSD-'.str_repeat('a',64),'provider_reference'=>'11111111-2222-4333-8444-555555555555','loan_id'=>42,'amount'=>'25.00','outcome'=>'paid','posted'=>true],$fields);
 $r=Illuminate\Http\Request::create('/v1/payment-result-sms','POST',$v);
 try {$res=$endpoint->handle($r,$sender);return [$res->getStatusCode(),json_decode($res->getContent(),true)];}
 catch(Illuminate\Validation\ValidationException $e){return [422,[]];}
}
[$status,$body]=smsCall();check($status===200&&$body['status']==='accepted','paid result accepted');
check(count($sender->sent)===1&&$sender->sent[0][0]==='260970000002','SMS goes to payer');
$first=App\Models\SmsMessage::first();check($first->metadata['template_key']==='payment.paid'&&$first->metadata['template_version']==='2026-12-10.2','template version recorded');
check(str_contains($sender->sent[0][1],'received and recorded')&&!str_contains($sender->sent[0][1],'Lipila'),'success wording');
check(str_contains($sender->sent[0][1],'10/12/2026 11:30 CAT.'),'notification converted from UTC to Zambia time');
check($first->metadata['notification_timezone']==='Africa/Lusaka','notification timezone audited');
Carbon\Carbon::setTestNow(Carbon\Carbon::parse('2026-12-10T09:40:00Z'));
smsCall();check(count($sender->sent)===1,'duplicate callback at a later time does not resend');
[$status]=smsCall(['phone'=>'260970000003']);check($status===409&&count($sender->sent)===1,'same result cannot change recipient');
[$status]=smsCall(['amount'=>'26.00']);check($status===409,'same result cannot change amount');
foreach([['outcome'=>'pending'],['outcome'=>'unknown'],['posted'=>false],['outcome'=>'failed','posted'=>true],['phone'=>'invalid'],['amount'=>'0.00'],['amount'=>'1e3'],['external_reference'=>'invalid']] as $fields){
 [$status]=smsCall($fields);check($status===422,'nonfinal or malformed result rejected');
}
check(count($sender->sent)===1,'invalid results never sent');
$failed=['external_reference'=>'USSD-'.str_repeat('b',64),'outcome'=>'failed','posted'=>false];
[$status,$body]=smsCall($failed);check($status===200&&$body['status']==='accepted','failure notification accepted');
check(str_contains($sender->sent[1][1],'not completed')&&!str_contains($sender->sent[1][1],'received and recorded'),'failure wording');
smsCall($failed);check(count($sender->sent)===2,'failure result deduplicated');
$sender->accept=false;
$uncertain=['external_reference'=>'USSD-'.str_repeat('c',64),'outcome'=>'failed','posted'=>false];
[$status,$body]=smsCall($uncertain);check($status===200&&$body['status']==='unknown','provider uncertainty retained');
smsCall($uncertain);check(count($sender->sent)===3,'uncertain delivery not automatically repeated');
$sender->throws=true;
[$status,$body]=smsCall(['external_reference'=>'USSD-'.str_repeat('d',64)]);check($body['status']==='unknown','sender exception isolated');
$sender->throws=false;$sender->accept=true;
$row=App\Models\SmsMessage::where('dedupe_key',hash('sha256','ussd-nyali-result-v1|USSD-'.str_repeat('a',64).'|paid'))->first();
$row->status='sending';$row->save();[$status,$body]=smsCall();check($body['status']==='unknown'&&count($sender->sent)===4,'interrupted sending intent never resent');
$n=App\Models\SmsMessage::count();config(['services.sms.dry_run'=>true]);[$status]=smsCall(['external_reference'=>'USSD-'.str_repeat('e',64)]);check($status===503&&App\Models\SmsMessage::count()===$n,'dry run cannot claim delivery');
config(['services.sms.dry_run'=>false,'services.sms.provider'=>'unsupported']);[$status]=smsCall(['external_reference'=>'USSD-'.str_repeat('e',64)]);check($status===503,'unconfigured provider blocked');
check(App\Models\SmsMessage::count()===4,'audit records retained once per result');
config(['services.sms.provider'=>'zamtel']);Carbon\Carbon::setTestNow(Carbon\Carbon::parse('2026-12-31T23:30:00Z'));
[$status,$body]=smsCall(['external_reference'=>'USSD-'.str_repeat('e',64)]);
check($status===200&&str_contains($sender->sent[4][1],'01/01/2027 01:30 CAT.'),'Zambia conversion crosses day and year correctly');
foreach($sender->sent as [$number,$message])check(strlen($message)<=160,'single SMS length');
echo json_encode(['passed'=>$checks,'database'=>'isolated sqlite','provider'=>'fake','real_sms_sent'=>false]);
