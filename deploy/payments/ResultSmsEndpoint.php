<?php
namespace MightyFin\Ussd;

use App\Models\SmsMessage;
use App\Services\SmsSender;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Cache;

require_once __DIR__.'/SmsTemplates.php';

// Private payment-result messages only. The gateway supplies freshly verified
// Nyali evidence; neither customer text nor arbitrary message templates are accepted.
final class ResultSmsEndpoint {
    public function handle(Request $request, SmsSender $sender) {
        $v=$request->validate([
            'phone'=>['required','string','regex:/^260[79][0-9]{8}$/'],
            'external_reference'=>['required','string','regex:/^USSD-[a-f0-9]{64}$/'],
            'provider_reference'=>'required|uuid','loan_id'=>'required|integer|min:1',
            'amount'=>['required','string','regex:/^(?:[1-9][0-9]{0,12}\.\d{2}|0\.(?:0[1-9]|[1-9][0-9]))$/'],
            'outcome'=>'required|in:paid,failed','posted'=>'required|boolean',
        ]);
        if(($v['outcome']==='paid')!==$v['posted'])return response()->json(['error'=>'INVALID_FINAL_RESULT'],422);
        if(config('services.sms.provider')!=='zamtel' || filter_var(config('services.sms.dry_run'),FILTER_VALIDATE_BOOLEAN)
            || !config('services.zamtel.api_key') || !config('services.zamtel.base_url') || !config('services.zamtel.sender_id')) {
            return response()->json(['error'=>'SMS_NOT_CONFIGURED'],503);
        }
        $dedupe=hash('sha256','ussd-nyali-result-v1|'.$v['external_reference'].'|'.$v['outcome']);
        ksort($v);$payloadHash=hash('sha256',json_encode($v,JSON_THROW_ON_ERROR));
        $lock=Cache::lock('ussd:result-sms:'.$dedupe,30);
        if(!$lock->get())return response()->json(['status'=>'processing'],202);
        try {
            $existing=SmsMessage::where('dedupe_key',$dedupe)->first();
            if($existing) {
                if(($existing->metadata['payload_hash']??null)!==$payloadHash)return response()->json(['error'=>'RESULT_CONFLICT'],409);
                return response()->json(['status'=>$existing->status==='sent'?'accepted':'unknown','sms_id'=>$existing->id]);
            }
            $short=substr($v['external_reference'],0,17);
            $templateKey='payment.'.$v['outcome'];
            $notificationAt=now('Africa/Lusaka');
            $text=SmsTemplates::render($templateKey,['amount'=>$v['amount'],'reference'=>$short,'notification_at'=>$notificationAt->format('d/m/Y H:i')],true);
            // Durable intent before sending. An interrupted or uncertain send is
            // never automatically repeated: Zamtel has no established dedupe key.
            $row=SmsMessage::create([
                'provider'=>'zamtel','recipient'=>$v['phone'],'recipient_hash'=>hash('sha256',$v['phone']),
                'message'=>$text,'message_hash'=>hash('sha256',$text),'dedupe_key'=>$dedupe,
                'status'=>'sending','attempts'=>1,'queued_at'=>now(),
                'metadata'=>['source'=>'ussd_nyali_payment_result','payload_hash'=>$payloadHash,
                    'template_key'=>$templateKey,'template_version'=>SmsTemplates::catalogue()['version'],
                    'notification_at'=>$notificationAt->toIso8601String(),'notification_timezone'=>'Africa/Lusaka',
                    'external_reference'=>$v['external_reference'],'provider_reference'=>$v['provider_reference'],
                    'loan_id'=>$v['loan_id'],'outcome'=>$v['outcome']],
            ]);
            config(['services.zamtel.timeout_ms'=>8000]);
            try { $accepted=$sender->send($v['phone'],$text); } catch(\Throwable $e) { $accepted=false; }
            $row->forceFill($accepted?['status'=>'sent','sent_at'=>now(),'last_error'=>null]:
                ['status'=>'unknown','last_error'=>'SMS acceptance unconfirmed; review before resend.'])->save();
            return response()->json(['status'=>$accepted?'accepted':'unknown','sms_id'=>$row->id]);
        } finally { $lock->release(); }
    }
}
